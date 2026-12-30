package service

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/antigravity"
	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/geminicli"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai"
	"github.com/Wei-Shaw/sub2api/internal/pkg/typesafe"
	"github.com/Wei-Shaw/sub2api/internal/pkg/xai"
)

type compositeRouteContextKey struct{}

type compositeRequestRoute struct {
	groupID  int64
	model    string
	decision CompositeRouteDecision
}

// WithCompositeRouteDecision pins dispatch and subsequent account selections to
// a single decision without changing the authenticated group or client model.
func WithCompositeRouteDecision(ctx context.Context, groupID int64, model string, decision CompositeRouteDecision) context.Context {
	return context.WithValue(ctx, compositeRouteContextKey{}, compositeRequestRoute{groupID, model, decision})
}

func compositeRouteFromContext(ctx context.Context) compositeRequestRoute {
	if ctx != nil {
		route, _ := ctx.Value(compositeRouteContextKey{}).(compositeRequestRoute)
		return route
	}
	return compositeRequestRoute{}
}

func ResolvedTargetPlatformFromContext(ctx context.Context) (string, bool) {
	decision := compositeRouteFromContext(ctx).decision
	return decision.TargetPlatform, decision.Matched && decision.TargetPlatform != ""
}

func compositePlatformForGroup(ctx context.Context, groupID *int64) (string, bool) {
	if groupID == nil || *groupID != compositeRouteFromContext(ctx).groupID {
		return "", false
	}
	return ResolvedTargetPlatformFromContext(ctx)
}

func ResolvedUpstreamModelFromContext(ctx context.Context) (string, bool) {
	decision := compositeRouteFromContext(ctx).decision
	return decision.UpstreamModel, decision.Matched && decision.UpstreamModel != ""
}

func CompositeRouteSourceFromContext(ctx context.Context) (string, bool) {
	decision := compositeRouteFromContext(ctx).decision
	source := strings.TrimSpace(decision.Source)
	return source, decision.Matched && source != ""
}

func RequestedPublicModelFromContext(ctx context.Context) (string, bool) {
	route := compositeRouteFromContext(ctx)
	model := strings.TrimSpace(route.model)
	return model, route.decision.Matched && model != ""
}

func explicitModelMappingClaims(account Account, model string) bool {
	if account.Credentials == nil || model == "" {
		return false
	}
	raw, ok := account.Credentials["model_mapping"].(map[string]any)
	if !ok || len(raw) == 0 {
		return false
	}
	explicit := make(map[string]string, len(raw))
	for k, v := range raw {
		if s, ok := v.(string); ok {
			explicit[k] = s
		}
	}
	if len(explicit) == 0 {
		return false
	}
	mapped, matched := resolveRequestedModelInMapping(explicit, model)
	return matched && strings.TrimSpace(mapped) != ""
}

func isCompositeAccountModelRouteAllowed(ctx context.Context, account *Account) bool {
	if account == nil {
		return false
	}
	if source, ok := CompositeRouteSourceFromContext(ctx); ok && source == CompositeRouteSourceAccount {
		if publicModel, modelOK := RequestedPublicModelFromContext(ctx); modelOK && !explicitModelMappingClaims(*account, publicModel) {
			return false
		}
	}
	return true
}

// applyCompositeChannelMapping applies an explicit target model without
// discarding the channel's pricing and restriction metadata.
func applyCompositeChannelMapping(ctx context.Context, groupID *int64, model string, mapping ChannelMappingResult) ChannelMappingResult {
	route := compositeRouteFromContext(ctx)
	if groupID != nil && *groupID == route.groupID && model == route.model && route.decision.MatchedRoute != nil {
		if upstream := route.decision.MatchedRoute.UpstreamModel; upstream != "" {
			mapping.Mapped, mapping.MappedModel = true, upstream
		}
	}
	return mapping
}

// SetCompositeRouteResolver installs the resolver used by composite gateway
// requests and the composite model catalog.
func (s *GatewayService) SetCompositeRouteResolver(resolver *CompositeRouteResolver) {
	if s != nil {
		s.compositeResolver = resolver
	}
}

// ResolveCompositeGatewayRoute is the request-side use of the injected resolver.
// Check configured ownership (not live availability) before trusting a name
// heuristic when multiple providers claim the model.
func (s *GatewayService) ResolveCompositeGatewayRoute(ctx context.Context, groupID int64, model, endpoint string) (*CompositeRouteDecision, error) {
	if s == nil || s.compositeResolver == nil {
		return nil, fmt.Errorf("composite routing is not configured")
	}
	return s.compositeResolver.resolveRequest(ctx, groupID, model, endpoint, s.accountRepo)
}

// CompositePublicModels lists enabled exact aliases. A prefix is a rule, not
// a model identifier, and must not be exposed as a callable model.
func (s *GatewayService) CompositePublicModels(ctx context.Context, groupID int64) ([]string, error) {
	return s.compositePublicModels(ctx, groupID, false, true)
}

// compositePlatformModels uses the same account snapshot for mapping and
// retirement. Decide fallback before filtering: an empty filtered list is final.
func compositePlatformModels(platform string, accounts []Account) []string {
	keys := make(map[string]struct{})
	for i := range accounts {
		// As in GetAvailableModels, any OpenAI passthrough account makes
		// the platform use defaults even if other accounts have mappings.
		if accounts[i].IsOpenAIPassthroughEnabled() {
			clear(keys)
			break
		}
		for id := range accounts[i].GetModelMapping() {
			keys[id] = struct{}{}
		}
	}
	ids := slices.Collect(maps.Keys(keys))
	if len(ids) == 0 {
		ids = compositeFallbackDefaultModelIDs(platform)
	}
	if platform == PlatformOpenAI {
		return filterRetiredOpenAIModelIDs(accounts, ids)
	}
	return ids
}

// CompositeCatalogModels combines exact aliases with defaults for linked
// schedulable platforms. It is intentionally limited to the public /v1 model
// catalog; Codex and Gemini native catalogs retain their alias-only semantics.
func (s *GatewayService) CompositeCatalogModels(ctx context.Context, groupID int64) ([]string, error) {
	if s == nil || s.compositeResolver == nil || s.compositeResolver.repo == nil {
		return nil, fmt.Errorf("composite routing is not configured")
	}
	routes, err := s.compositeResolver.repo.ListByGroup(ctx, groupID, false)
	if err != nil {
		return nil, err
	}
	if s.accountRepo == nil {
		return nil, fmt.Errorf("composite account repository is not configured")
	}
	accounts, err := s.accountRepo.ListSchedulableByGroupID(ctx, groupID)
	if err != nil {
		return nil, err
	}
	byPlatform := make(map[string][]Account)
	for i := range accounts {
		account := accounts[i]
		switch account.Platform {
		case PlatformAnthropic, PlatformGemini, PlatformOpenAI, PlatformAntigravity, PlatformGrok:
			byPlatform[account.Platform] = append(byPlatform[account.Platform], account)
		case PlatformTypeSafe:
			if isServableTypeSafeAccount(&account) {
				byPlatform[account.Platform] = append(byPlatform[account.Platform], account)
			}
		}
	}
	hasServableTypeSafe := len(byPlatform[PlatformTypeSafe]) > 0
	ownershipAccounts := accounts
	if !hasServableTypeSafe {
		if owners, ok := s.accountRepo.(CompositeOwnershipRepository); ok {
			loaded, ownerErr := owners.ListByGroupForCompositeOwnership(ctx, groupID)
			if ownerErr != nil {
				return nil, fmt.Errorf("load composite model ownership: %w", ownerErr)
			}
			ownershipAccounts = loaded
		}
	}
	aliases, err := compositePublicModelsFromRoutes(routes, false, hasServableTypeSafe)
	if err != nil {
		return nil, err
	}
	models := aliases
	for platform, pool := range byPlatform {
		models = append(models, compositePlatformModels(platform, pool)...)
	}
	seen := make(map[string]struct{}, len(models))
	result := make([]string, 0, len(models))
	for _, model := range models {
		model = strings.TrimSpace(model)
		if model == "" {
			continue
		}
		if _, ok := seen[model]; ok {
			continue
		}
		if !hasServableTypeSafe && compositeModelTargetsOnlyTypeSafe(routes, ownershipAccounts, model) {
			continue
		}
		seen[model] = struct{}{}
		result = append(result, model)
	}
	slices.Sort(result)
	return result, nil
}

var compositeNonAnyRouteEndpoints = []string{
	CompositeRouteEndpointMessages,
	CompositeRouteEndpointCountTokens,
	CompositeRouteEndpointChatCompletions,
	CompositeRouteEndpointResponses,
	CompositeRouteEndpointEmbeddings,
	CompositeRouteEndpointImages,
	CompositeRouteEndpointGemini,
}

// compositeModelTargetsOnlyTypeSafe reports whether a composite catalog
// candidate effectively resolves only to PlatformTypeSafe (via explicit exact
// or prefix route, account ownership, or detector fallback), so it is filtered
// out of /v1/models whenever no servable TypeSafe account exists even if
// another platform's account mapping advertises the same model ID.
func compositeModelTargetsOnlyTypeSafe(routes []CompositeModelRoute, accounts []Account, model string) bool {
	anyDecision, anyErr := resolveCompositeRule(routes, model, CompositeRouteEndpointAny)
	if anyErr == nil && anyDecision != nil && anyDecision.Matched {
		if anyDecision.TargetPlatform != PlatformTypeSafe {
			return false
		}
		for _, ep := range compositeNonAnyRouteEndpoints {
			epDecision, epErr := resolveCompositeRule(routes, model, ep)
			if epErr == nil && epDecision != nil && epDecision.Matched && epDecision.TargetPlatform != PlatformTypeSafe {
				return false
			}
		}
		return true
	}
	matchedAnyEndpointRule := false
	hasNonTypeSafeEndpointRule := false
	for _, ep := range compositeNonAnyRouteEndpoints {
		epDecision, epErr := resolveCompositeRule(routes, model, ep)
		if epErr == nil && epDecision != nil && epDecision.Matched {
			matchedAnyEndpointRule = true
			if epDecision.TargetPlatform != PlatformTypeSafe {
				hasNonTypeSafeEndpointRule = true
				break
			}
		}
	}
	if matchedAnyEndpointRule {
		return !hasNonTypeSafeEndpointRule
	}
	ownership := resolveCompositeAccountModel(model, accounts)
	if ownership.Matched {
		return ownership.TargetPlatform == PlatformTypeSafe
	}
	if ownership.Ambiguous && compositeOwnershipRequiresExplicitRoute(model, accounts) {
		return false
	}
	if platform, ok := DetectModelPlatform(model); ok {
		return platform == PlatformTypeSafe
	}
	return false
}

func compositeFallbackDefaultModelIDs(platform string) []string {
	switch platform {
	case PlatformAnthropic:
		return claude.DefaultModelIDs()
	case PlatformGemini:
		ids := make([]string, 0, len(geminicli.DefaultModels))
		for _, model := range geminicli.DefaultModels {
			ids = append(ids, model.ID)
		}
		return ids
	case PlatformOpenAI:
		return openai.DefaultModelIDs()
	case PlatformAntigravity:
		models := antigravity.DefaultModels()
		ids := make([]string, 0, len(models))
		for _, model := range models {
			ids = append(ids, model.ID)
		}
		return ids
	case PlatformGrok:
		return xai.DefaultModelIDs()
	case PlatformTypeSafe:
		return []string{typesafe.JevLatestModel}
	default:
		return nil
	}
}

// CompositeGeminiModels lists public aliases usable on the native /v1beta endpoint.
func (s *GatewayService) CompositeGeminiModels(ctx context.Context, groupID int64) ([]string, error) {
	return s.compositePublicModels(ctx, groupID, true, false)
}

func IsCompositeAntigravityGemini(platform, model string) bool {
	family, ok := DetectModelPlatform(model)
	return platform == PlatformAntigravity && ok && family == PlatformGemini && IsSafeGeminiModelPathSegment(model)
}

func (s *GatewayService) compositePublicModels(ctx context.Context, groupID int64, geminiOnly bool, includeTypeSafe bool) ([]string, error) {
	if s == nil || s.compositeResolver == nil || s.compositeResolver.repo == nil {
		return nil, fmt.Errorf("composite routing is not configured")
	}
	routes, err := s.compositeResolver.repo.ListByGroup(ctx, groupID, false)
	if err != nil {
		return nil, err
	}
	return compositePublicModelsFromRoutes(routes, geminiOnly, includeTypeSafe)
}

func compositePublicModelsFromRoutes(routes []CompositeModelRoute, geminiOnly bool, includeTypeSafe bool) ([]string, error) {
	// Resolve each alias from a single catalog snapshot. An applicable exact
	// rule always beats a prefix, including an endpoint-specific prefix.
	models := make(map[string][]CompositeModelRoute)
	for _, route := range routes {
		model := strings.TrimSpace(route.PublicModel)
		if !route.Enabled || route.MatchType != CompositeRouteMatchExact || model == "" {
			continue
		}
		if geminiOnly && (route.Endpoint != CompositeRouteEndpointAny && route.Endpoint != CompositeRouteEndpointGemini || !IsSafeGeminiModelPathSegment(model)) {
			continue
		}
		models[model] = append(models[model], route)
	}
	ids := make([]string, 0, len(models))
	for id, rows := range models {
		if geminiOnly {
			decision, err := resolveCompositeRule(rows, id, CompositeRouteEndpointGemini)
			if err != nil {
				return nil, err
			}
			if decision == nil || !IsCompositeAntigravityGemini(decision.TargetPlatform, decision.UpstreamModel) {
				continue
			}
		} else if !includeTypeSafe {
			hasNonTypeSafe := false
			for _, row := range rows {
				if row.TargetPlatform != PlatformTypeSafe {
					hasNonTypeSafe = true
					break
				}
			}
			if !hasNonTypeSafe {
				continue
			}
		}
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids, nil
}
