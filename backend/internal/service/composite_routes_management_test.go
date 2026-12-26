//go:build unit

package service

import (
	"context"
	"errors"
	"math/rand"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

type t03GroupRepo struct {
	GroupRepository
	group *Group
	err   error
}

func (r t03GroupRepo) GetByIDLite(context.Context, int64) (*Group, error) { return r.group, r.err }
func (r t03GroupRepo) GetByID(context.Context, int64) (*Group, error)     { return r.group, r.err }

type t03AccountRepo struct {
	AccountRepository
	accounts []Account
}

func (r t03AccountRepo) ListSchedulableByGroupID(context.Context, int64) ([]Account, error) {
	return r.accounts, nil
}
func (r t03AccountRepo) ListByGroup(context.Context, int64) ([]Account, error) {
	return r.accounts, nil
}

type t03Store struct {
	routes []CompositeModelRoute
	calls  int
	err    error
}

func (s *t03Store) ListByGroup(_ context.Context, groupID int64, disabled bool) ([]CompositeModelRoute, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	result := make([]CompositeModelRoute, 0)
	for _, r := range s.routes {
		if r.GroupID == groupID && (disabled || r.Enabled) {
			result = append(result, r)
		}
	}
	return result, nil
}
func (s *t03Store) Create(_ context.Context, r *CompositeModelRoute) error {
	s.calls++
	r.ID = int64(len(s.routes) + 1)
	s.routes = append(s.routes, *r)
	return nil
}
func (s *t03Store) Update(_ context.Context, r *CompositeModelRoute) error {
	s.calls++
	for i, v := range s.routes {
		if v.ID == r.ID && v.GroupID == r.GroupID {
			s.routes[i] = *r
			return nil
		}
	}
	return ErrCompositeRouteNotFound
}
func (s *t03Store) Delete(_ context.Context, g, id int64) error {
	s.calls++
	for i, r := range s.routes {
		if r.ID == id && r.GroupID == g {
			s.routes = append(s.routes[:i], s.routes[i+1:]...)
			return nil
		}
	}
	return ErrCompositeRouteNotFound
}

func TestCompositeKimiK3(t *testing.T) {
	const groupID int64 = 2905
	store := &t03Store{}
	resolver := NewCompositeRouteResolver(store)

	decision, err := resolver.Resolve(context.Background(), groupID, "kimi-k3", CompositeRouteEndpointResponses, nil)
	require.NoError(t, err)
	require.True(t, decision.Matched)
	require.Equal(t, PlatformKimi, decision.TargetPlatform)
	require.Equal(t, "kimi-k3", decision.UpstreamModel)
	require.Equal(t, "detector", decision.Source)

	store.routes = []CompositeModelRoute{{
		ID: 1, GroupID: groupID, PublicModel: "kimi-k3", MatchType: CompositeRouteMatchExact,
		TargetPlatform: PlatformOpenAI, UpstreamModel: "gpt-5.6", Endpoint: CompositeRouteEndpointResponses, Enabled: true,
	}}
	decision, err = resolver.Resolve(context.Background(), groupID, "kimi-k3", CompositeRouteEndpointResponses, nil)
	require.NoError(t, err)
	require.True(t, decision.Matched)
	require.Equal(t, PlatformOpenAI, decision.TargetPlatform)
	require.Equal(t, "gpt-5.6", decision.UpstreamModel)
	require.Equal(t, "route", decision.Source)
}

func TestCompositeRouteResolverAC01(t *testing.T) {
	ctx := context.Background()
	store := &t03Store{routes: []CompositeModelRoute{
		{ID: 1, GroupID: 1, PublicModel: "gpt-5", MatchType: "prefix", TargetPlatform: PlatformOpenAI, Endpoint: "any", Enabled: true},
		{ID: 2, GroupID: 1, PublicModel: "claude-", MatchType: "prefix", TargetPlatform: PlatformAnthropic, Endpoint: "any", Enabled: true},
	}}
	resolver := NewCompositeRouteResolver(store)
	for _, tc := range []struct {
		model, platform string
		id              int64
	}{{"gpt-5.4", PlatformOpenAI, 1}, {"claude-sonnet-5", PlatformAnthropic, 2}} {
		t.Run(tc.model, func(t *testing.T) {
			got, err := resolver.Resolve(ctx, 1, tc.model, "messages", nil)
			require.NoError(t, err)
			require.True(t, got.Matched)
			require.Equal(t, "route", got.Source)
			require.Equal(t, tc.platform, got.TargetPlatform)
			require.Equal(t, tc.id, got.MatchedRoute.ID)
			require.Equal(t, tc.model, got.UpstreamModel)
		})
	}
	store.routes[0].PublicModel = "gpt-5*"
	got, err := resolver.Resolve(ctx, 1, "gpt-5.4", "messages", nil)
	require.NoError(t, err)
	require.Nil(t, got.MatchedRoute)
	require.Equal(t, "detector", got.Source)
	got, err = resolver.Resolve(ctx, 1, "gpt-5*literal", "messages", nil)
	require.NoError(t, err)
	require.Equal(t, int64(1), got.MatchedRoute.ID)
	require.Equal(t, "route", got.Source)
	store.err = errors.New("resolver storage failure")
	_, err = resolver.Resolve(ctx, 1, "gpt-5.4", "messages", nil)
	require.EqualError(t, err, "resolver storage failure")
}

// V09-AC219 (TestCompositeRouteTieBreak): check the matcher, management
// preview and request-side resolver against the same shuffled rows.
func TestCompositeRouteResolverTieBreak(t *testing.T) {
	base := CompositeModelRoute{ID: 20, GroupID: 1, PublicModel: "gpt-5", MatchType: "prefix", TargetPlatform: PlatformOpenAI, Endpoint: "any", Priority: 100, Enabled: true}
	cases := []struct {
		name  string
		a, b  CompositeModelRoute
		model string
	}{}
	add := func(name string, modifyA, modifyB func(*CompositeModelRoute), model string) {
		a, b := base, base
		modifyA(&a)
		modifyB(&b)
		cases = append(cases, struct {
			name  string
			a, b  CompositeModelRoute
			model string
		}{name, a, b, model})
	}
	add("exact over endpoint prefix", func(r *CompositeModelRoute) { r.ID = 1; r.MatchType = "exact"; r.PublicModel = "gpt-5.4" }, func(r *CompositeModelRoute) { r.Endpoint = "responses" }, "gpt-5.4")
	add("endpoint over length", func(r *CompositeModelRoute) { r.ID = 1; r.Endpoint = "responses" }, func(r *CompositeModelRoute) { r.PublicModel = "gpt-5.4" }, "gpt-5.4-pro")
	add("length over priority", func(r *CompositeModelRoute) { r.ID = 1; r.PublicModel = "gpt-5.4" }, func(r *CompositeModelRoute) { r.Priority = -10 }, "gpt-5.4-pro")
	add("priority over id", func(r *CompositeModelRoute) { r.ID = 30; r.Priority = 0 }, func(r *CompositeModelRoute) { r.ID = 1 }, "gpt-5.4")
	add("id", func(r *CompositeModelRoute) { r.ID = 1 }, func(r *CompositeModelRoute) { r.ID = 2 }, "gpt-5.4")
	add("not a glob", func(r *CompositeModelRoute) { r.ID = 1 }, func(r *CompositeModelRoute) { r.PublicModel = "gpt-5*" }, "gpt-5.4")
	add("literal star", func(r *CompositeModelRoute) { r.ID = 30; r.PublicModel = "gpt-5*" }, func(r *CompositeModelRoute) {}, "gpt-5*literal")
	store := &t03Store{}
	resolver := NewCompositeRouteResolver(store)
	preview := NewCompositeRouteService(store, t03GroupRepo{group: &Group{ID: 1, Platform: PlatformComposite}}, nil, resolver)
	gateway := &GatewayService{compositeResolver: resolver}
	random := rand.New(rand.NewSource(219))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for i := 0; i < 30; i++ {
				routes := []CompositeModelRoute{tc.a, tc.b}
				random.Shuffle(len(routes), func(i, j int) { routes[i], routes[j] = routes[j], routes[i] })
				got, ok := matchCompositeRoute(routes, tc.model, "responses")
				require.True(t, ok)
				require.Equal(t, tc.a.ID, got.ID)
				store.routes = routes
				decision, err := preview.Preview(t.Context(), 1, tc.model, "responses")
				require.NoError(t, err)
				require.Equal(t, "route", decision.Source)
				require.Equal(t, &got, decision.MatchedRoute)
				actual, err := gateway.ResolveCompositeGatewayRoute(t.Context(), 1, tc.model, "responses")
				require.NoError(t, err)
				require.Equal(t, decision, actual)
			}
		})
	}
	star := base
	star.PublicModel = "gpt-5*"
	_, ok := matchCompositeRoute([]CompositeModelRoute{star}, "gpt-5.4", "responses")
	require.False(t, ok)
	_, ok = matchCompositeRoute([]CompositeModelRoute{star}, "gpt-5*literal", "responses")
	require.True(t, ok)
	base.Enabled = false
	_, ok = matchCompositeRoute([]CompositeModelRoute{base}, "gpt-5.4", "responses")
	require.False(t, ok)
}

func TestCompositeRouteValidationAndEndpoints(t *testing.T) {
	for _, platform := range []string{PlatformAnthropic, PlatformOpenAI, PlatformGemini, PlatformAntigravity, PlatformGrok, PlatformKimi, PlatformZhipu, PlatformDeepSeek} {
		route := CompositeModelRoute{PublicModel: " alias ", TargetPlatform: platform}
		require.NoError(t, NormalizeCompositeModelRoute(&route))
		require.Equal(t, "alias", route.PublicModel)
		require.Equal(t, "exact", route.MatchType)
		require.Equal(t, "any", route.Endpoint)
	}
	for _, platform := range []string{PlatformComposite, PlatformSeedace, PlatformOllama, "unknown", ""} {
		route := CompositeModelRoute{PublicModel: "alias", TargetPlatform: platform}
		require.Error(t, NormalizeCompositeModelRoute(&route))
	}
	endpoints := []string{"any", "messages", "count_tokens", "responses", "chat_completions", "embeddings", "images", "gemini"}
	for _, endpoint := range endpoints {
		route := CompositeModelRoute{ID: 1, PublicModel: "alias", TargetPlatform: PlatformGemini, Endpoint: endpoint, Enabled: true}
		require.NoError(t, NormalizeCompositeModelRoute(&route))
		for _, requestEndpoint := range endpoints {
			_, ok := matchCompositeRoute([]CompositeModelRoute{route}, "alias", requestEndpoint)
			require.Equal(t, endpoint == CompositeRouteEndpointAny || endpoint == requestEndpoint, ok, "rule %s, request %s", endpoint, requestEndpoint)
		}
	}
	for _, mutation := range []func(*CompositeModelRoute){func(r *CompositeModelRoute) { r.Endpoint = "typo" }, func(r *CompositeModelRoute) { r.MatchType = "glob" }, func(r *CompositeModelRoute) { r.PublicModel = " " }, func(r *CompositeModelRoute) { r.Priority = 2147483648 }} {
		route := CompositeModelRoute{PublicModel: "alias", TargetPlatform: PlatformOpenAI}
		mutation(&route)
		require.Error(t, NormalizeCompositeModelRoute(&route))
	}
}

func TestCompositeRoutePreview(t *testing.T) {
	ctx := context.Background()
	store := &t03Store{}
	accounts := t03AccountRepo{accounts: []Account{{Platform: PlatformKimi, Credentials: map[string]any{"model_mapping": map[string]any{"company-model": "kimi-k2"}}}}}
	svc := NewCompositeRouteService(store, t03GroupRepo{group: &Group{ID: 1, Platform: PlatformComposite}}, accounts, NewCompositeRouteResolver(store))
	saved, err := svc.Save(ctx, 1, 0, CompositeModelRoute{PublicModel: "gpt-5", MatchType: "prefix", TargetPlatform: PlatformOpenAI, Endpoint: "responses", Enabled: true})
	require.NoError(t, err)
	exact, err := svc.Save(ctx, 1, 0, CompositeModelRoute{PublicModel: "gpt-5.4", TargetPlatform: PlatformAntigravity, UpstreamModel: "gemini-4-argon-high", Endpoint: "responses", Enabled: true})
	require.NoError(t, err)
	decision, err := svc.Preview(ctx, 1, "gpt-5.4", "responses")
	require.NoError(t, err)
	require.Equal(t, "route", decision.Source)
	require.Equal(t, exact.ID, decision.MatchedRoute.ID)
	require.Equal(t, "gemini-4-argon-high", decision.UpstreamModel)
	runtime, err := svc.resolver.Resolve(ctx, 1, "gpt-5.4", "responses", nil)
	require.NoError(t, err)
	require.Equal(t, decision, runtime)
	exact.Enabled = false
	_, err = svc.Save(ctx, 1, exact.ID, *exact)
	require.NoError(t, err)
	decision, err = svc.Preview(ctx, 1, "gpt-5.4", "responses")
	require.NoError(t, err)
	require.Equal(t, saved.ID, decision.MatchedRoute.ID)
	require.Equal(t, "gpt-5.4", decision.UpstreamModel)
	all, err := svc.List(ctx, 1)
	require.NoError(t, err)
	require.Len(t, all, 2)
	require.NoError(t, svc.Delete(ctx, 1, saved.ID))
	decision, err = svc.Preview(ctx, 1, "gpt-5.4", "responses")
	require.NoError(t, err)
	require.Equal(t, "detector", decision.Source)
	require.Nil(t, decision.MatchedRoute)
	decision, err = svc.Preview(ctx, 1, "company-model", "messages")
	require.NoError(t, err)
	require.Equal(t, "account_model", decision.Source)
	require.Equal(t, PlatformKimi, decision.TargetPlatform)
	decision, err = svc.Preview(ctx, 1, "unknown-model", "gemini")
	require.NoError(t, err)
	require.False(t, decision.Matched)
	require.False(t, decision.Ambiguous)
	decision = resolveCompositeAccountModel("company-model", append(accounts.accounts, Account{Platform: PlatformOpenAI, Credentials: map[string]any{"model_mapping": map[string]any{"company-model": "gpt-5.4"}}}))
	require.True(t, decision.Ambiguous)
	require.False(t, decision.Matched)
	require.Equal(t, []string{"kimi", "openai"}, decision.CandidatePlatforms)
	store.err = errors.New("read failure")
	_, err = svc.Preview(ctx, 1, "gpt-5.4", "responses")
	require.EqualError(t, err, "read failure")
}

type ac88OwnershipRepo struct {
	t03AccountRepo
	reads int
}

func (r *ac88OwnershipRepo) ListByGroup(context.Context, int64) ([]Account, error) {
	var active []Account
	for _, account := range r.accounts {
		if account.Status == StatusActive {
			active = append(active, account)
		}
	}
	return active, nil
}

func (r *ac88OwnershipRepo) ListByGroupForCompositeOwnership(context.Context, int64) ([]Account, error) {
	r.reads++
	return r.accounts, nil
}

func (*ac88OwnershipRepo) ListSchedulableByGroupID(context.Context, int64) ([]Account, error) {
	return nil, nil // Simulate an empty scheduling pool.
}

func TestCompositeRoutePreviewGatewayOwnershipAC88(t *testing.T) {
	owner := func(platform, kind string) Account {
		return Account{Platform: platform, Type: kind, Status: StatusActive, Schedulable: true, Credentials: map[string]any{
			"model_mapping": map[string]any{"gpt-5.4": "mapped", "company-model": "mapped"},
		}}
	}
	openai, kimi := owner(PlatformOpenAI, AccountTypeAPIKey), owner(PlatformKimi, AccountTypeAPIKey)
	oauth := []Account{owner(PlatformOpenAI, AccountTypeOAuth), owner(PlatformAnthropic, AccountTypeOAuth)}
	paused, disabled, errored, limited, disabledOAuth := kimi, kimi, kimi, kimi, oauth[0]
	paused.Schedulable = false
	disabled.Status, errored.Status, disabledOAuth.Status = StatusDisabled, StatusError, StatusDisabled
	reset := time.Now().Add(time.Hour)
	limited.RateLimitResetAt = &reset
	for _, tc := range []struct {
		name, model      string
		owners           []Account
		source, platform string
	}{
		{"OAuth conflict", "gpt-5.4", oauth, "error", ""},
		{"setup token conflict", "gpt-5.4", []Account{owner(PlatformOpenAI, AccountTypeSetupToken), kimi}, "error", ""},
		{"API keys with detector", "gpt-5.4", []Account{openai, kimi}, "detector", PlatformOpenAI},
		{"API keys without detector", "company-model", []Account{openai, kimi}, "ambiguity", ""},
		{"paused owner beats detector", "gpt-5.4", []Account{paused}, "account_model", PlatformKimi},
		{"disabled owner beats detector", "gpt-5.4", []Account{disabled}, "account_model", PlatformKimi},
		{"errored owner beats detector", "gpt-5.4", []Account{errored}, "account_model", PlatformKimi},
		{"rate-limited owner beats detector", "gpt-5.4", []Account{limited}, "account_model", PlatformKimi},
		{"disabled OAuth conflict", "gpt-5.4", []Account{disabledOAuth, kimi}, "error", ""},
		{"no owners", "company-model", nil, "none", ""},
		{"route beats conflict", "gpt-5.4", oauth, "route", PlatformKimi},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &t03Store{}
			if tc.source == "route" {
				store.routes = []CompositeModelRoute{{ID: 1, GroupID: 1, PublicModel: tc.model, TargetPlatform: tc.platform, Enabled: true}}
			}
			repo := &ac88OwnershipRepo{t03AccountRepo: t03AccountRepo{accounts: tc.owners}}
			resolver := NewCompositeRouteResolver(store)
			preview := NewCompositeRouteService(store, t03GroupRepo{group: &Group{ID: 1, Platform: PlatformComposite}}, repo, resolver)
			gateway := &GatewayService{accountRepo: repo, compositeResolver: resolver}
			got, previewErr := preview.Preview(t.Context(), 1, tc.model, "responses")
			actual, gatewayErr := gateway.ResolveCompositeGatewayRoute(t.Context(), 1, tc.model, "responses")
			require.Equal(t, 2, store.calls)
			if tc.source == "route" {
				require.Zero(t, repo.reads)
			} else {
				require.Equal(t, 2, repo.reads)
			}
			if tc.source == "error" {
				for _, err := range []error{previewErr, gatewayErr} {
					require.Error(t, err)
					require.Equal(t, http.StatusBadRequest, infraerrors.Code(err))
					require.Equal(t, "INVALID_COMPOSITE_ROUTE", infraerrors.Reason(err))
					require.Equal(t, `Model "gpt-5.4" is mapped on multiple provider platforms; configure an explicit composite route`, infraerrors.Message(err))
				}
				return
			}
			require.NoError(t, previewErr)
			require.NoError(t, gatewayErr)
			require.Equal(t, got, actual)
			require.Equal(t, tc.source, got.Source)
			require.Equal(t, tc.platform, got.TargetPlatform)
			require.Equal(t, tc.platform != "", got.Matched)
			require.Equal(t, tc.source == "ambiguity", got.Ambiguous)
			if got.Ambiguous {
				require.Equal(t, []string{PlatformKimi, PlatformOpenAI}, got.CandidatePlatforms)
			}
		})
	}
}

func TestCompositeRoutePreviewExactOverPrefixAC02(t *testing.T) {
	const publicModel = "shared-model"
	store := &t03Store{routes: []CompositeModelRoute{
		{ID: 1, GroupID: 1, PublicModel: publicModel, MatchType: CompositeRouteMatchPrefix, TargetPlatform: PlatformAnthropic, UpstreamModel: "prefix-model", Endpoint: CompositeRouteEndpointAny, Enabled: true},
		{ID: 2, GroupID: 1, PublicModel: publicModel, MatchType: CompositeRouteMatchExact, TargetPlatform: PlatformOpenAI, UpstreamModel: "exact-model", Endpoint: CompositeRouteEndpointAny, Enabled: true},
	}}
	resolver := NewCompositeRouteResolver(store)
	preview := NewCompositeRouteService(store, t03GroupRepo{group: &Group{ID: 1, Platform: PlatformComposite}}, nil, resolver)

	decision, err := preview.Preview(context.Background(), 1, publicModel, CompositeRouteEndpointResponses)
	require.NoError(t, err)
	require.Equal(t, "route", decision.Source)
	require.NotNil(t, decision.MatchedRoute)
	require.Equal(t, int64(2), decision.MatchedRoute.ID)
	require.Equal(t, PlatformOpenAI, decision.TargetPlatform)
	require.Equal(t, "exact-model", decision.UpstreamModel)

	request, err := resolver.Resolve(context.Background(), 1, publicModel, CompositeRouteEndpointResponses, nil)
	require.NoError(t, err)
	require.Equal(t, decision, request)
}

func TestCompositeRoutesRejectMissingAndNonCompositeGroupsBeforeStore(t *testing.T) {
	for _, tc := range []struct {
		name      string
		group     *Group
		err, want error
	}{{"nil", nil, nil, ErrGroupNotFound}, {"deleted", nil, ErrGroupNotFound, ErrGroupNotFound}, {"concrete", &Group{ID: 1, Platform: PlatformOpenAI}, nil, ErrNotCompositeGroup}} {
		t.Run(tc.name, func(t *testing.T) {
			store := &t03Store{}
			svc := NewCompositeRouteService(store, t03GroupRepo{group: tc.group, err: tc.err}, nil, NewCompositeRouteResolver(store))
			ctx := context.Background()
			_, err := svc.List(ctx, 1)
			require.ErrorIs(t, err, tc.want)
			_, err = svc.Save(ctx, 1, 0, CompositeModelRoute{})
			require.ErrorIs(t, err, tc.want)
			require.ErrorIs(t, svc.Delete(ctx, 1, 1), tc.want)
			_, err = svc.Preview(ctx, 1, "gpt-5.4", "responses")
			require.ErrorIs(t, err, tc.want)
			require.Zero(t, store.calls)
		})
	}
}

type ac210GroupRepo struct {
	t03GroupRepo
	lookups []context.Context
}

func (r *ac210GroupRepo) GetByIDLite(ctx context.Context, id int64) (*Group, error) {
	r.lookups = append(r.lookups, ctx)
	return r.t03GroupRepo.GetByIDLite(ctx, id)
}

type ac210AccountRepo struct {
	AccountRepository
	selections []context.Context
}

func (r *ac210AccountRepo) ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]Account, error) {
	r.selections = append(r.selections, ctx)
	if groupID != 404 || platform != PlatformOpenAI {
		return nil, nil
	}
	return []Account{{ID: 7, Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Status: StatusActive, Schedulable: true}}, nil
}

func TestCompositeGatewayMissingGroupStopsBeforeContextAndRouting(t *testing.T) {
	for _, repoErr := range []error{nil, ErrGroupNotFound} {
		store := &t03Store{}
		groups := &ac210GroupRepo{t03GroupRepo: t03GroupRepo{err: repoErr}}
		accounts := &ac210AccountRepo{}
		svc := &GatewayService{groupRepo: groups, accountRepo: accounts, compositeResolver: NewCompositeRouteResolver(store)}
		id := int64(404)
		ctx := context.Background()
		require.NotPanics(t, func() {
			account, err := svc.SelectAccountForModelWithExclusions(ctx, &id, "", "gpt-5.4", nil)
			require.ErrorIs(t, err, ErrGroupNotFound)
			require.Nil(t, account)
			selection, err := svc.SelectAccountWithLoadAwareness(ctx, &id, "", "gpt-5.4", nil, "", 0)
			require.ErrorIs(t, err, ErrGroupNotFound)
			require.Nil(t, selection)
		})
		// 查组是缺组路径最后一个可观察点。这里只验证查组时未注入、返回
		// ErrGroupNotFound、无 panic 且不进入路由/选池，不推断内部未创建派生 context。
		require.Len(t, groups.lookups, 2)
		for _, lookup := range groups.lookups {
			require.Nil(t, lookup.Value(ctxkey.Group))
			require.Nil(t, lookup.Value(compositeRouteContextKey{}))
		}
		require.Empty(t, accounts.selections)
		require.Zero(t, store.calls)
	}
}

func TestCompositeGatewayExistingGroupPreservesRouteAC210(t *testing.T) {
	group := &Group{ID: 404, Platform: PlatformComposite, Status: StatusActive, Hydrated: true}
	store := &t03Store{routes: []CompositeModelRoute{{
		ID: 9, GroupID: group.ID, PublicModel: "alias", MatchType: CompositeRouteMatchExact,
		Endpoint: CompositeRouteEndpointResponses, TargetPlatform: PlatformOpenAI, UpstreamModel: "gpt-5.4", Enabled: true,
	}}}
	accounts := &ac210AccountRepo{}
	svc := &GatewayService{groupRepo: t03GroupRepo{group: group}, accountRepo: accounts, compositeResolver: NewCompositeRouteResolver(store)}
	decision, err := svc.ResolveCompositeGatewayRoute(t.Context(), group.ID, "alias", CompositeRouteEndpointResponses)
	require.NoError(t, err)
	require.Equal(t, &store.routes[0], decision.MatchedRoute)
	require.Equal(t, PlatformOpenAI, decision.TargetPlatform)
	require.Equal(t, "gpt-5.4", decision.UpstreamModel)
	ctx := WithCompositeRouteDecision(t.Context(), group.ID, "alias", *decision)
	account, err := svc.SelectAccountForModelWithExclusions(ctx, &group.ID, "", decision.UpstreamModel, nil)
	require.NoError(t, err)
	require.Equal(t, int64(7), account.ID)
	selection, err := svc.SelectAccountWithLoadAwareness(ctx, &group.ID, "", decision.UpstreamModel, nil, "", 0)
	require.NoError(t, err)
	require.Equal(t, int64(7), selection.Account.ID)
	require.Len(t, accounts.selections, 2)
	for _, selected := range accounts.selections {
		require.Same(t, group, selected.Value(ctxkey.Group))
		require.Equal(t, compositeRequestRoute{group.ID, "alias", *decision}, compositeRouteFromContext(selected))
	}
	require.Equal(t, 1, store.calls)
}

func TestCompositeGroupSkipsMixedChannelWarning(t *testing.T) {
	accounts := t03AccountRepo{accounts: []Account{{ID: 1, Platform: PlatformAntigravity}}}
	svc := &adminServiceImpl{groupRepo: t03GroupRepo{group: &Group{ID: 1, Platform: PlatformComposite}}, accountRepo: accounts}
	require.NoError(t, svc.checkMixedChannelRisk(context.Background(), 0, PlatformAnthropic, []int64{1}))
	svc.groupRepo = t03GroupRepo{group: &Group{ID: 1, Platform: PlatformAnthropic}}
	var mixed *MixedChannelError
	require.ErrorAs(t, svc.checkMixedChannelRisk(context.Background(), 0, PlatformAnthropic, []int64{1}), &mixed)
}
