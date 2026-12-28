package service

// Composite routing is shared by management previews and the Codex directory.

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Wei-Shaw/sub2api/internal/domain"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

const (
	CompositeRouteMatchExact  = "exact"
	CompositeRouteMatchPrefix = "prefix"

	CompositeRouteEndpointAny             = "any"
	CompositeRouteEndpointMessages        = "messages"
	CompositeRouteEndpointCountTokens     = "count_tokens"
	CompositeRouteEndpointResponses       = "responses"
	CompositeRouteEndpointChatCompletions = "chat_completions"
	CompositeRouteEndpointEmbeddings      = "embeddings"
	CompositeRouteEndpointImages          = "images"
	CompositeRouteEndpointGemini          = "gemini"
)

// CompositeModelRoute maps one public model identifier in a composite group to
// the concrete provider/model that should handle the request.
type CompositeModelRoute struct {
	ID             int64  `json:"id"`
	GroupID        int64  `json:"group_id"`
	PublicModel    string `json:"public_model"`
	MatchType      string `json:"match_type"`
	TargetPlatform string `json:"target_platform"`
	UpstreamModel  string `json:"upstream_model"`
	Endpoint       string `json:"endpoint"`
	Priority       int    `json:"priority"`
	Enabled        bool   `json:"enabled"`
	Notes          string `json:"notes"`
}

// CompositeModelRouteRepository lists the routes configured for a group.
type CompositeModelRouteRepository interface {
	ListByGroup(ctx context.Context, groupID int64, includeDisabled bool) ([]CompositeModelRoute, error)
}

// CompositeModelRouteStore extends the read-only boundary without breaking
// existing manifest readers and test doubles.
type CompositeModelRouteStore interface {
	CompositeModelRouteRepository
	Create(ctx context.Context, route *CompositeModelRoute) error
	Update(ctx context.Context, route *CompositeModelRoute) error
	Delete(ctx context.Context, groupID, routeID int64) error
}

var (
	ErrCompositeRouteNotFound = infraerrors.NotFound("COMPOSITE_ROUTE_NOT_FOUND", "composite route not found")
	ErrCompositeRouteExists   = infraerrors.New(http.StatusBadRequest, "COMPOSITE_ROUTE_EXISTS", "a route for this endpoint, match type and public model already exists")
	ErrNotCompositeGroup      = infraerrors.Conflict("NOT_COMPOSITE_GROUP", "composite routes require a composite group")
)

// CompositeRouteDecision is shared by internal resolver callers. The management
// handler projects it onto the public preview contract (rule and nullable targets).
type CompositeRouteDecision struct {
	Matched            bool                 `json:"matched"`
	MatchedRoute       *CompositeModelRoute `json:"matched_route"`
	TargetPlatform     string               `json:"target_platform"`
	UpstreamModel      string               `json:"upstream_model"`
	Source             string               `json:"source"`
	Ambiguous          bool                 `json:"ambiguous"`
	CandidatePlatforms []string             `json:"candidate_platforms,omitempty"`
}

func invalidCompositeRoute(message string) error {
	return infraerrors.New(http.StatusBadRequest, "INVALID_COMPOSITE_ROUTE", message)
}

func validCompositeEndpoint(endpoint string) bool {
	return endpoint == CompositeRouteEndpointAny || normalizeCompositeRouteEndpoint(endpoint) == endpoint
}

// NormalizeCompositeModelRoute validates writes, rather than silently coercing
// an invalid endpoint or match type into a broader routing rule.
func NormalizeCompositeModelRoute(route *CompositeModelRoute) error {
	if route == nil {
		return invalidCompositeRoute("route is required")
	}
	route.PublicModel = strings.TrimSpace(route.PublicModel)
	route.UpstreamModel = strings.TrimSpace(route.UpstreamModel)
	route.Notes = strings.TrimSpace(route.Notes)
	if utf8.RuneCountInString(route.Notes) > 2000 {
		return invalidCompositeRoute("notes must be at most 2000 characters")
	}
	route.TargetPlatform = strings.ToLower(strings.TrimSpace(route.TargetPlatform))
	route.MatchType = strings.ToLower(strings.TrimSpace(route.MatchType))
	route.Endpoint = strings.ToLower(strings.TrimSpace(route.Endpoint))
	if route.MatchType == "" {
		route.MatchType = CompositeRouteMatchExact
	}
	if route.Endpoint == "" {
		route.Endpoint = CompositeRouteEndpointAny
	}
	if route.PublicModel == "" || utf8.RuneCountInString(route.PublicModel) > 200 || utf8.RuneCountInString(route.UpstreamModel) > 200 {
		return invalidCompositeRoute("public_model is required; model names must be at most 200 characters")
	}
	if route.MatchType != CompositeRouteMatchExact && route.MatchType != CompositeRouteMatchPrefix {
		return invalidCompositeRoute("match_type must be exact or prefix")
	}
	if !validCompositeEndpoint(route.Endpoint) {
		return invalidCompositeRoute("unsupported endpoint")
	}
	if !isConcreteRequestPlatform(route.TargetPlatform) {
		return invalidCompositeRoute("unsupported target_platform")
	}
	if route.Priority < -2147483648 || route.Priority > 2147483647 {
		return invalidCompositeRoute("priority must fit a signed 32-bit integer")
	}
	return nil
}

// CompositeRouteService validates the owning group before any route read/write.
// No preview performs scheduling, token refresh or upstream requests.
type CompositeRouteService struct {
	store    CompositeModelRouteStore
	groups   GroupRepository
	accounts AccountRepository
	resolver *CompositeRouteResolver
}

func NewCompositeRouteService(store CompositeModelRouteStore, groups GroupRepository, accounts AccountRepository, resolver *CompositeRouteResolver) *CompositeRouteService {
	return &CompositeRouteService{store: store, groups: groups, accounts: accounts, resolver: resolver}
}

func (s *CompositeRouteService) requireGroup(ctx context.Context, groupID int64) error {
	if groupID <= 0 {
		return ErrGroupNotFound
	}
	group, err := s.groups.GetByIDLite(ctx, groupID)
	if err != nil {
		return err
	}
	if group == nil {
		return ErrGroupNotFound
	}
	if group.Platform != PlatformComposite {
		return ErrNotCompositeGroup
	}
	return nil
}

func (s *CompositeRouteService) List(ctx context.Context, groupID int64) ([]CompositeModelRoute, error) {
	if err := s.requireGroup(ctx, groupID); err != nil {
		return nil, err
	}
	return s.store.ListByGroup(ctx, groupID, true)
}

// Get includes disabled routes so partial updates retain every omitted field.
func (s *CompositeRouteService) Get(ctx context.Context, groupID, routeID int64) (*CompositeModelRoute, error) {
	routes, err := s.List(ctx, groupID)
	if err != nil {
		return nil, err
	}
	for _, route := range routes {
		if route.ID == routeID {
			return &route, nil
		}
	}
	return nil, ErrCompositeRouteNotFound
}

func (s *CompositeRouteService) Save(ctx context.Context, groupID, routeID int64, route CompositeModelRoute) (*CompositeModelRoute, error) {
	if err := s.requireGroup(ctx, groupID); err != nil {
		return nil, err
	}
	route.ID, route.GroupID = routeID, groupID
	if err := NormalizeCompositeModelRoute(&route); err != nil {
		return nil, err
	}
	var err error
	if routeID == 0 {
		err = s.store.Create(ctx, &route)
	} else {
		err = s.store.Update(ctx, &route)
	}
	if err != nil {
		return nil, err
	}
	return &route, nil
}

func (s *CompositeRouteService) Delete(ctx context.Context, groupID, routeID int64) error {
	if err := s.requireGroup(ctx, groupID); err != nil {
		return err
	}
	return s.store.Delete(ctx, groupID, routeID)
}

func (s *CompositeRouteService) Preview(ctx context.Context, groupID int64, model, endpoint string) (*CompositeRouteDecision, error) {
	if err := s.requireGroup(ctx, groupID); err != nil {
		return nil, err
	}
	model, endpoint = strings.TrimSpace(model), strings.ToLower(strings.TrimSpace(endpoint))
	if endpoint == "" {
		endpoint = CompositeRouteEndpointAny
	}
	if model == "" || utf8.RuneCountInString(model) > 200 || !validCompositeEndpoint(endpoint) {
		return nil, invalidCompositeRoute("model must contain 1 to 200 characters and endpoint must be valid")
	}
	if s.accounts == nil {
		return s.resolver.Resolve(ctx, groupID, model, endpoint, nil)
	}
	return s.resolver.resolveRequest(ctx, groupID, model, endpoint, s.accounts)
}

// CompositeOwnershipRepository reads configured model owners, including disabled
// and errored accounts that the regular ListByGroup query excludes.
type CompositeOwnershipRepository interface {
	ListByGroupForCompositeOwnership(ctx context.Context, groupID int64) ([]Account, error)
}

// resolveRequest reads configured ownership only on a route miss. Load the full
// group, not the schedulable pool: throttling or pausing must not change routing.
func (r *CompositeRouteResolver) resolveRequest(ctx context.Context, groupID int64, model, endpoint string, repo AccountRepository) (*CompositeRouteDecision, error) {
	return r.resolve(ctx, groupID, model, endpoint, func() ([]Account, error) {
		if repo == nil {
			return nil, fmt.Errorf("composite account repository is not configured")
		}
		listOwners := repo.ListByGroup // compatibility for repositories without a separate ownership query
		if owners, ok := repo.(CompositeOwnershipRepository); ok {
			listOwners = owners.ListByGroupForCompositeOwnership
		}
		accounts, err := listOwners(ctx, groupID)
		if err != nil {
			return nil, fmt.Errorf("load composite model ownership: %w", err)
		}
		return accounts, nil
	})
}

// Resolve uses an existing snapshot of the configured accounts.
func (r *CompositeRouteResolver) Resolve(ctx context.Context, groupID int64, model, endpoint string, accounts []Account) (*CompositeRouteDecision, error) {
	return r.resolve(ctx, groupID, model, endpoint, func() ([]Account, error) { return accounts, nil })
}

func (r *CompositeRouteResolver) resolve(ctx context.Context, groupID int64, model, endpoint string, loadAccounts func() ([]Account, error)) (*CompositeRouteDecision, error) {
	if r == nil || r.repo == nil {
		return nil, fmt.Errorf("composite route repository is not configured")
	}
	routes, err := r.repo.ListByGroup(ctx, groupID, false)
	if err != nil {
		return nil, err
	}
	if decision, err := resolveCompositeRule(routes, model, endpoint); decision != nil || err != nil {
		return decision, err
	}
	accounts, err := loadAccounts()
	if err != nil {
		return nil, err
	}
	ownership := resolveCompositeAccountModel(model, accounts)
	if ownership.Matched {
		return ownership, nil
	}
	if ownership.Ambiguous && compositeOwnershipRequiresExplicitRoute(model, accounts) {
		return nil, invalidCompositeRoute(fmt.Sprintf("Model %q is mapped on multiple provider platforms; configure an explicit composite route", model))
	}
	if platform, ok := DetectModelPlatform(model); ok {
		return &CompositeRouteDecision{Matched: true, TargetPlatform: platform, UpstreamModel: model, Source: "detector"}, nil
	}
	return ownership, nil
}

func resolveCompositeRule(routes []CompositeModelRoute, model, endpoint string) (*CompositeRouteDecision, error) {
	if route, ok := matchCompositeRoute(routes, model, endpoint); ok {
		for i := range routes {
			other := routes[i]
			if !other.Enabled || strings.TrimSpace(other.PublicModel) != strings.TrimSpace(route.PublicModel) ||
				normalizeCompositeRouteMatchType(other.MatchType) != route.MatchType || normalizeCompositeRouteEndpoint(other.Endpoint) != route.Endpoint {
				continue
			}
			if other.TargetPlatform != route.TargetPlatform || other.UpstreamModel != route.UpstreamModel {
				return nil, invalidCompositeRoute("contradictory effective routes")
			}
		}
		if !isConcreteRequestPlatform(route.TargetPlatform) {
			return nil, invalidCompositeRoute("stored route has an unsupported target_platform")
		}
		upstream := route.UpstreamModel
		if upstream == "" {
			upstream = model
		}
		return &CompositeRouteDecision{Matched: true, MatchedRoute: &route, TargetPlatform: route.TargetPlatform, UpstreamModel: upstream, Source: "route"}, nil
	}
	return nil, nil
}

// compositeOwnershipRequiresExplicitRoute preserves the safety boundary for
// OpenAI-gateway OAuth credentials. Their cross-provider model mappings cannot
// be resolved by a detector heuristic, so both management preview and gateway
// dispatch require an explicit route with the same public error.
func compositeOwnershipRequiresExplicitRoute(model string, accounts []Account) bool {
	for i := range accounts {
		account := &accounts[i]
		if !domain.UsesOpenAIGateway(account.Platform) ||
			(account.Type != AccountTypeOAuth && account.Type != AccountTypeSetupToken) {
			continue
		}
		if _, claims := account.ResolveMappedModel(model); claims {
			return true
		}
	}
	return false
}

func resolveCompositeAccountModel(model string, accounts []Account) *CompositeRouteDecision {
	platforms := make(map[string]struct{})
	for i := range accounts {
		account := &accounts[i]
		if !isConcreteRequestPlatform(account.Platform) {
			continue
		}
		if _, matched := account.ResolveMappedModel(model); matched {
			platforms[account.Platform] = struct{}{}
		}
	}
	decision := &CompositeRouteDecision{Source: "none", UpstreamModel: model}
	for platform := range platforms {
		decision.CandidatePlatforms = append(decision.CandidatePlatforms, platform)
	}
	sort.Strings(decision.CandidatePlatforms)
	if len(platforms) == 1 {
		decision.Matched, decision.Source, decision.TargetPlatform = true, "account_model", decision.CandidatePlatforms[0]
	} else if len(platforms) > 1 {
		decision.Ambiguous, decision.Source = true, "ambiguity"
	}
	return decision
}

// CompositeRouteResolver resolves a public model through explicit group routes.
type CompositeRouteResolver struct {
	repo CompositeModelRouteRepository
}

func NewCompositeRouteResolver(repo CompositeModelRouteRepository) *CompositeRouteResolver {
	return &CompositeRouteResolver{repo: repo}
}

func normalizeCompositeRouteEndpoint(endpoint string) string {
	endpoint = strings.ToLower(strings.TrimSpace(endpoint))
	if endpoint == "" {
		return CompositeRouteEndpointAny
	}
	switch endpoint {
	case CompositeRouteEndpointMessages, CompositeRouteEndpointCountTokens,
		CompositeRouteEndpointResponses, CompositeRouteEndpointChatCompletions,
		CompositeRouteEndpointEmbeddings, CompositeRouteEndpointImages, CompositeRouteEndpointGemini:
		return endpoint
	default:
		return CompositeRouteEndpointAny
	}
}

func normalizeCompositeRouteMatchType(matchType string) string {
	matchType = strings.ToLower(strings.TrimSpace(matchType))
	switch matchType {
	case CompositeRouteMatchPrefix:
		return CompositeRouteMatchPrefix
	default:
		return CompositeRouteMatchExact
	}
}

// matchCompositeRoute returns the best matching enabled route for model at the
// given endpoint. Exact matches beat prefix matches; among equals, endpoint
// specificity, longer public prefixes, lower priority, then ID break ties.
func matchCompositeRoute(routes []CompositeModelRoute, model, endpoint string) (CompositeModelRoute, bool) {
	if len(routes) == 0 {
		return CompositeModelRoute{}, false
	}
	endpoint = normalizeCompositeRouteEndpoint(endpoint)

	type candidate struct {
		route          CompositeModelRoute
		matchStrength  int
		endpointWeight int
		prefixLen      int
	}
	candidates := make([]candidate, 0, len(routes))
	for _, route := range routes {
		if !route.Enabled {
			continue
		}
		route.Endpoint = normalizeCompositeRouteEndpoint(route.Endpoint)
		if route.Endpoint != endpoint && route.Endpoint != CompositeRouteEndpointAny {
			continue
		}
		route.MatchType = normalizeCompositeRouteMatchType(route.MatchType)
		publicModel := strings.TrimSpace(route.PublicModel)
		if publicModel == "" {
			continue
		}

		matchStrength := 0
		prefixLen := len(publicModel)
		switch route.MatchType {
		case CompositeRouteMatchExact:
			if publicModel != model {
				continue
			}
			matchStrength = 2
		case CompositeRouteMatchPrefix:
			if !strings.HasPrefix(model, publicModel) {
				continue
			}
			matchStrength = 1
		default:
			continue
		}
		endpointWeight := 0
		if route.Endpoint == endpoint {
			endpointWeight = 1
		}
		candidates = append(candidates, candidate{
			route:          route,
			matchStrength:  matchStrength,
			endpointWeight: endpointWeight,
			prefixLen:      prefixLen,
		})
	}
	if len(candidates) == 0 {
		return CompositeModelRoute{}, false
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.matchStrength != b.matchStrength {
			return a.matchStrength > b.matchStrength
		}
		if a.endpointWeight != b.endpointWeight {
			return a.endpointWeight > b.endpointWeight
		}
		if a.prefixLen != b.prefixLen {
			return a.prefixLen > b.prefixLen
		}
		if a.route.Priority != b.route.Priority {
			return a.route.Priority < b.route.Priority
		}
		return a.route.ID < b.route.ID
	})
	return candidates[0].route, true
}

// DetectModelPlatform maps common public model IDs to the concrete provider
// platform used by sub2api. Ambiguous names return false so composite groups
// fail closed instead of guessing.
func DetectModelPlatform(model string) (string, bool) {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if normalized == "" {
		return "", false
	}

	normalized = strings.TrimPrefix(normalized, "models/")
	if slash := strings.IndexByte(normalized, '/'); slash > 0 {
		provider := strings.TrimSpace(normalized[:slash])
		rest := strings.TrimSpace(normalized[slash+1:])
		switch provider {
		case "anthropic", "claude":
			return PlatformAnthropic, true
		case "openai", "chatgpt":
			return PlatformOpenAI, true
		case "google", "google-ai-studio", "gemini":
			return PlatformGemini, true
		case "xai", "x-ai", "grok":
			return PlatformGrok, true
		case "kimi", "moonshot":
			if isKimiFamilyModel(rest) {
				return PlatformKimi, true
			}
			return "", false
		case "zhipu", "glm", "bigmodel":
			return PlatformZhipu, true
		case "deepseek":
			return PlatformDeepSeek, true
		case "minimax":
			return PlatformMiniMax, true
		case "typesafe", "jev":
			return PlatformTypeSafe, true
		}
		if rest != "" {
			normalized = strings.TrimPrefix(rest, "models/")
		}
	}

	switch {
	case strings.HasPrefix(normalized, "anthropic.claude-"),
		strings.HasPrefix(normalized, "claude-"):
		return PlatformAnthropic, true
	case strings.HasPrefix(normalized, "gpt-"),
		strings.HasPrefix(normalized, "chatgpt-"),
		strings.HasPrefix(normalized, "codex-"),
		strings.HasPrefix(normalized, "text-embedding-"),
		strings.HasPrefix(normalized, "text-moderation-"),
		strings.HasPrefix(normalized, "omni-moderation-"),
		strings.HasPrefix(normalized, "dall-e-"),
		strings.HasPrefix(normalized, "gpt-image-"),
		strings.HasPrefix(normalized, "tts-"),
		strings.HasPrefix(normalized, "whisper-"),
		hasOpenAISeriesPrefix(normalized):
		return PlatformOpenAI, true
	case strings.HasPrefix(normalized, "gemini-"),
		strings.HasPrefix(normalized, "learnlm-"):
		return PlatformGemini, true
	case normalized == "grok" || strings.HasPrefix(normalized, "grok-"):
		return PlatformGrok, true
	case isKimiFamilyModel(normalized):
		return PlatformKimi, true
	case strings.HasPrefix(normalized, "glm-"):
		return PlatformZhipu, true
	case strings.HasPrefix(normalized, "deepseek-"):
		return PlatformDeepSeek, true
	case strings.HasPrefix(normalized, "minimax-"),
		strings.HasPrefix(normalized, "abab5"),
		strings.HasPrefix(normalized, "abab6"),
		strings.HasPrefix(normalized, "abab7"):
		return PlatformMiniMax, true
	case normalized == "jev-latest" || strings.HasPrefix(normalized, "jev-"):
		return PlatformTypeSafe, true
	default:
		return "", false
	}
}

func hasOpenAISeriesPrefix(model string) bool {
	for _, prefix := range []string{"o1", "o3", "o4", "o5"} {
		if model == prefix || strings.HasPrefix(model, prefix+"-") {
			return true
		}
	}
	return false
}

func isConcreteRequestPlatform(platform string) bool {
	switch platform {
	case PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok,
		PlatformKimi, PlatformZhipu, PlatformDeepSeek, PlatformMiniMax, PlatformTypeSafe:
		return true
	default:
		return false
	}
}
