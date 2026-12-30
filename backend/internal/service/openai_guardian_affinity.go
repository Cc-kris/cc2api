package service

import (
	"bytes"
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

const (
	codexAutoReviewModel      = "codex-auto-review"
	codexParentThreadIDHeader = "x-codex-parent-thread-id"
	codexTurnMetadataHeader   = "x-codex-turn-metadata"
)

type openAIGuardianParentAffinityContextKey struct{}

type openAIGuardianParentAffinity struct {
	currentSessionHash string
	legacySessionHash  string
}

// WithOpenAIGuardianParentAffinity records a Codex review request's parent
// thread as a routing hint. The hint is resolved against the current group's
// sticky-session namespace later; client headers never carry an account ID.
// Any duplicate conflicting header, malformed metadata JSON, or non-string
// lineage field abandons the hint and falls back to ordinary selection.
func WithOpenAIGuardianParentAffinity(ctx context.Context, c *gin.Context, body []byte, requestedModel string) context.Context {
	if ctx == nil || c == nil || c.Request == nil || !strings.EqualFold(strings.TrimSpace(requestedModel), codexAutoReviewModel) {
		return ctx
	}

	subagentHeader, ok := unambiguousLineageHeaderValue(c.Request.Header, openAISubagentHeader, true)
	if !ok {
		return ctx
	}
	parentHeader, ok := unambiguousLineageHeaderValue(c.Request.Header, codexParentThreadIDHeader, false)
	if !ok {
		return ctx
	}

	subagentCandidates := make([]string, 0, 4)
	parentCandidates := make([]string, 0, 4)
	if subagentHeader != "" {
		subagentCandidates = append(subagentCandidates, subagentHeader)
	}
	if parentHeader != "" {
		parentCandidates = append(parentCandidates, parentHeader)
	}

	headerMetaValues := c.Request.Header.Values(codexTurnMetadataHeader)
	var firstHeaderMetaParent, firstHeaderMetaSubagent string
	for i, rawHeaderMeta := range headerMetaValues {
		metaParent, metaSubagent, metaOK := parseCodexTurnMetadataLineage(rawHeaderMeta)
		if !metaOK {
			return ctx
		}
		if i == 0 {
			firstHeaderMetaParent = metaParent
			firstHeaderMetaSubagent = metaSubagent
		} else if metaParent != firstHeaderMetaParent || metaSubagent != firstHeaderMetaSubagent {
			return ctx
		}
		if metaSubagent != "" {
			subagentCandidates = append(subagentCandidates, metaSubagent)
		}
		if metaParent != "" {
			parentCandidates = append(parentCandidates, metaParent)
		}
	}

	bodyParents, bodySubagents, bodyOK := parseCodexBodyLineageMetadata(body)
	if !bodyOK {
		return ctx
	}
	subagentCandidates = append(subagentCandidates, bodySubagents...)
	parentCandidates = append(parentCandidates, bodyParents...)

	if !hasUnambiguousOpenAICodexReviewSubagent(subagentCandidates...) {
		return ctx
	}

	parentID := ""
	for _, candidate := range parentCandidates {
		if candidate == "" {
			continue
		}
		if parentID != "" && parentID != candidate {
			return ctx
		}
		parentID = candidate
	}
	if parentID == "" {
		return ctx
	}

	currentHash, legacyHash := deriveOpenAISessionHashes(parentID)
	if currentHash == "" {
		return ctx
	}
	return context.WithValue(ctx, openAIGuardianParentAffinityContextKey{}, openAIGuardianParentAffinity{
		currentSessionHash: currentHash,
		legacySessionHash:  legacyHash,
	})
}

func unambiguousLineageHeaderValue(header http.Header, key string, foldCase bool) (string, bool) {
	values := header.Values(key)
	if len(values) == 0 {
		return "", true
	}
	normalize := func(v string) string {
		v = strings.TrimSpace(v)
		if foldCase {
			return strings.ToLower(v)
		}
		return v
	}
	first := normalize(values[0])
	for _, v := range values[1:] {
		if normalize(v) != first {
			return "", false
		}
	}
	return first, true
}

func parseCodexTurnMetadataLineage(raw string) (parentID string, subagentKind string, ok bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !gjson.Valid(trimmed) {
		return "", "", false
	}
	parsed := gjson.Parse(trimmed)
	if !parsed.IsObject() || hasDuplicateJSONObjectKeys(parsed) {
		return "", "", false
	}
	parentID, ok = extractStrictOptionalJSONString(parsed, "parent_thread_id")
	if !ok {
		return "", "", false
	}
	subagentKind, ok = extractStrictOptionalJSONString(parsed, "subagent_kind")
	if !ok {
		return "", "", false
	}
	subagentKind = strings.ToLower(subagentKind)
	return parentID, subagentKind, true
}

func parseCodexBodyLineageMetadata(body []byte) (parents []string, subagents []string, ok bool) {
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, nil, true
	}
	if !gjson.ValidBytes(body) {
		return nil, nil, false
	}
	payload := openAIRequestPayloadView(body)
	clientMeta := payload.Get("client_metadata")
	if !clientMeta.Exists() || clientMeta.Type == gjson.Null {
		return nil, nil, true
	}
	if !clientMeta.IsObject() || hasDuplicateJSONObjectKeys(clientMeta) {
		return nil, nil, false
	}
	if rawMeta := clientMeta.Get(codexTurnMetadataHeader); rawMeta.Exists() {
		if rawMeta.Type != gjson.String {
			return nil, nil, false
		}
		metaParent, metaSubagent, metaOK := parseCodexTurnMetadataLineage(rawMeta.Str)
		if !metaOK {
			return nil, nil, false
		}
		if metaParent != "" {
			parents = append(parents, metaParent)
		}
		if metaSubagent != "" {
			subagents = append(subagents, metaSubagent)
		}
	}
	if subField := clientMeta.Get(openAISubagentHeader); subField.Exists() {
		if subField.Type != gjson.String {
			return nil, nil, false
		}
		if v := strings.ToLower(strings.TrimSpace(subField.Str)); v != "" {
			subagents = append(subagents, v)
		}
	}
	if parentField := clientMeta.Get(codexParentThreadIDHeader); parentField.Exists() {
		if parentField.Type != gjson.String {
			return nil, nil, false
		}
		if v := strings.TrimSpace(parentField.Str); v != "" {
			parents = append(parents, v)
		}
	}
	return parents, subagents, true
}

func extractStrictOptionalJSONString(obj gjson.Result, key string) (string, bool) {
	field := obj.Get(key)
	if !field.Exists() {
		return "", true
	}
	if field.Type != gjson.String {
		return "", false
	}
	return strings.TrimSpace(field.Str), true
}

func hasUnambiguousOpenAICodexReviewSubagent(candidates ...string) bool {
	subagent := ""
	for _, candidate := range candidates {
		candidate = strings.ToLower(strings.TrimSpace(candidate))
		if candidate == "" {
			continue
		}
		if subagent != "" && subagent != candidate {
			return false
		}
		subagent = candidate
	}
	return subagent == "guardian" || subagent == "review"
}

func openAIGuardianParentAffinityFromContext(ctx context.Context) (openAIGuardianParentAffinity, bool) {
	if ctx == nil {
		return openAIGuardianParentAffinity{}, false
	}
	affinity, ok := ctx.Value(openAIGuardianParentAffinityContextKey{}).(openAIGuardianParentAffinity)
	return affinity, ok && affinity.currentSessionHash != ""
}

func preserveOpenAIGuardianParentBinding(ctx context.Context, sessionHash string) bool {
	affinity, ok := openAIGuardianParentAffinityFromContext(ctx)
	if !ok {
		return false
	}
	sessionHash = strings.TrimSpace(sessionHash)
	return sessionHash != "" && (sessionHash == affinity.currentSessionHash || sessionHash == affinity.legacySessionHash)
}

func (s *OpenAIGatewayService) resolveOpenAIGuardianParentAccountID(ctx context.Context, groupID *int64) int64 {
	if s == nil || s.cache == nil {
		return 0
	}
	affinity, ok := openAIGuardianParentAffinityFromContext(ctx)
	if !ok {
		return 0
	}
	lookupCtx := withOpenAILegacySessionHash(ctx, affinity.legacySessionHash)
	accountID, err := s.getStickySessionAccountID(lookupCtx, groupID, affinity.currentSessionHash)
	if err != nil || accountID <= 0 {
		return 0
	}
	return accountID
}
