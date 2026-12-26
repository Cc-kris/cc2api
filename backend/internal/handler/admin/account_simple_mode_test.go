//go:build unit

package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type simpleAccountAdminStub struct {
	stubAdminService
	updated *service.UpdateAccountInput
}

func (s *simpleAccountAdminStub) GetAccount(_ context.Context, _ int64) (*service.Account, error) {
	return &s.accounts[0], nil
}

func (s *simpleAccountAdminStub) UpdateAccount(_ context.Context, _ int64, input *service.UpdateAccountInput) (*service.Account, error) {
	s.updated = input
	account := &s.accounts[0]
	if input.Name != "" {
		account.Name = input.Name
	}
	if input.GroupIDs != nil {
		account.GroupIDs = append([]int64(nil), (*input.GroupIDs)...)
		groupsByID := make(map[int64]*service.Group, len(account.Groups))
		for _, group := range account.Groups {
			if group != nil {
				groupsByID[group.ID] = group
			}
		}
		for i := range s.groups {
			groupsByID[s.groups[i].ID] = &s.groups[i]
		}
		groups := make([]*service.Group, 0, len(account.GroupIDs))
		accountGroups := make([]service.AccountGroup, 0, len(account.GroupIDs))
		for i, groupID := range account.GroupIDs {
			group := groupsByID[groupID]
			if group == nil {
				continue
			}
			groups = append(groups, group)
			accountGroups = append(accountGroups, service.AccountGroup{AccountID: account.ID, GroupID: groupID, Priority: i + 1, Group: group})
		}
		account.Groups = groups
		account.AccountGroups = accountGroups
	}
	return account, nil
}

func (s *simpleAccountAdminStub) GetGroup(_ context.Context, id int64) (*service.Group, error) {
	for i := range s.groups {
		if s.groups[i].ID == id {
			return &s.groups[i], nil
		}
	}
	return nil, service.ErrGroupNotFound
}

func TestSimpleModeAccountUpdateAllowsNewStandardGroup(t *testing.T) {
	ordinary := &service.Group{ID: 101, Name: "ordinary", Platform: service.PlatformAnthropic}
	newOrdinary := service.Group{ID: 103, Name: "new ordinary", Platform: service.PlatformAnthropic, Status: service.StatusActive}
	stub := &simpleAccountAdminStub{}
	stub.groups = []service.Group{newOrdinary}
	stub.accounts = []service.Account{{
		ID: 1, Name: "account", Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth,
		GroupIDs: []int64{101}, Groups: []*service.Group{ordinary},
		AccountGroups: []service.AccountGroup{{AccountID: 1, GroupID: 101, Group: ordinary}},
	}}
	h := &AccountHandler{adminService: stub, cfg: &config.Config{RunMode: config.RunModeSimple}}
	r := gin.New()
	r.PUT("/accounts/:id", h.Update)

	rec := simpleModeRequest(r, http.MethodPut, "/accounts/1", `{"group_ids":[101,103]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{101, 103}, *stub.updated.GroupIDs)
	require.Equal(t, []int64{101, 103}, stub.accounts[0].GroupIDs)
	var result struct {
		Data struct {
			Groups []simpleModeGroupReference `json:"groups"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	require.Len(t, result.Data.Groups, 2)
	require.Equal(t, newOrdinary.ID, result.Data.Groups[1].ID)
}

func TestSimpleModeAccountUpdateRejectsNewCompositeGroup(t *testing.T) {
	ordinary := &service.Group{ID: 101, Name: "ordinary", Platform: service.PlatformAnthropic}
	stub := &simpleAccountAdminStub{}
	stub.groups = []service.Group{{ID: 102, Name: "hidden composite", Platform: service.PlatformComposite, Status: service.StatusActive}}
	stub.accounts = []service.Account{{
		ID: 1, Name: "account", Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth,
		GroupIDs: []int64{101}, Groups: []*service.Group{ordinary},
		AccountGroups: []service.AccountGroup{{AccountID: 1, GroupID: 101, Group: ordinary}},
	}}
	h := &AccountHandler{adminService: stub, cfg: &config.Config{RunMode: config.RunModeSimple}}
	r := gin.New()
	r.PUT("/accounts/:id", h.Update)

	rec := simpleModeRequest(r, http.MethodPut, "/accounts/1", `{"group_ids":[101,102]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "composite")
	require.Nil(t, stub.updated)
	require.Equal(t, []int64{101}, stub.accounts[0].GroupIDs)
}

func TestSimpleModeAccountUpdateReplacesOnlyOrdinaryGroups(t *testing.T) {
	ordinary := &service.Group{ID: 101, Platform: service.PlatformAnthropic}
	composite := &service.Group{ID: 102, Platform: service.PlatformComposite}
	stub := &simpleAccountAdminStub{}
	stub.groups = []service.Group{{ID: 103, Platform: service.PlatformAnthropic, Status: service.StatusActive}}
	stub.accounts = []service.Account{{
		ID: 1, Name: "account", Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth,
		GroupIDs: []int64{101, 102}, Groups: []*service.Group{ordinary, composite},
	}}
	h := &AccountHandler{adminService: stub, cfg: &config.Config{RunMode: config.RunModeSimple}}
	r := gin.New()
	r.PUT("/accounts/:id", h.Update)

	// Missing and soft-deleted groups both surface as ErrGroupNotFound.
	rec := simpleModeRequest(r, http.MethodPut, "/accounts/1", `{"name":"changed","group_ids":[103,999]}`)
	require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
	require.Contains(t, rec.Body.String(), "INVALID_SIMPLE_MODE_GROUP")
	require.Contains(t, rec.Body.String(), "999")
	require.Nil(t, stub.updated)
	require.Equal(t, "account", stub.accounts[0].Name)
	require.Equal(t, []int64{101, 102}, stub.accounts[0].GroupIDs)

	rec = simpleModeRequest(r, http.MethodPut, "/accounts/1", `{"group_ids":[103,103]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{103, 102}, *stub.updated.GroupIDs)
	require.Equal(t, []int64{103, 102}, stub.accounts[0].GroupIDs)
	require.Len(t, stub.accounts[0].Groups, 2)
	require.Same(t, composite, stub.accounts[0].Groups[1])
}

func TestSimpleModeAccountGroupReferences(t *testing.T) {
	ordinary := &service.Group{ID: 101, Name: "ordinary", Platform: service.PlatformOpenAI, RateMultiplier: 3}
	composite := &service.Group{ID: 102, Name: "not-visible", Platform: service.PlatformComposite}
	stub := &simpleAccountAdminStub{}
	stub.accounts = []service.Account{{
		ID: 1, Name: "account", Platform: service.PlatformOpenAI,
		GroupIDs: []int64{101, 102, 103}, Groups: []*service.Group{ordinary, composite},
		AccountGroups: []service.AccountGroup{{AccountID: 1, GroupID: 101, Group: ordinary}, {AccountID: 1, GroupID: 102, Group: composite}},
	}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	h := &AccountHandler{adminService: stub, cfg: cfg}
	r := gin.New()
	r.GET("/accounts", h.List)
	r.GET("/accounts/:id", h.GetByID)

	for _, mode := range []string{config.RunModeSimple, config.RunModeStandard, config.RunModeSimple} {
		cfg.RunMode = mode
		for _, path := range []string{"/accounts/1", "/accounts", "/accounts?lite=true"} {
			rec := simpleModeRequest(r, http.MethodGet, path, "")
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var envelope struct{ Data map[string]any }
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &envelope))
			row := envelope.Data
			if rows, ok := envelope.Data["items"].([]any); ok {
				require.Len(t, rows, 1)
				row = rows[0].(map[string]any)
			}
			if mode == config.RunModeSimple {
				require.Equal(t, []any{map[string]any{"id": float64(101), "name": "ordinary", "platform": "openai"}}, row["groups"], path)
				require.Equal(t, []any{float64(101)}, row["group_ids"])
				require.NotContains(t, row, "account_groups")
			} else {
				require.Equal(t, []any{float64(101), float64(102), float64(103)}, row["group_ids"])
				if path != "/accounts?lite=true" {
					require.Contains(t, row, "account_groups")
					require.Contains(t, row["groups"].([]any)[0], "rate_multiplier")
				} else {
					require.NotContains(t, row, "groups")
				}
			}
		}
	}
	require.Equal(t, []int64{101, 102, 103}, stub.accounts[0].GroupIDs)
	require.Len(t, stub.accounts[0].AccountGroups, 2)
}

func TestSimpleModeAccountUpdateKeepsCompositeGroups(t *testing.T) {
	ordinary := &service.Group{ID: 101, Name: "ordinary", Platform: service.PlatformAnthropic}
	composite := &service.Group{ID: 102, Name: "hidden composite", Platform: service.PlatformComposite}
	stub := &simpleAccountAdminStub{}
	stub.accounts = []service.Account{{
		ID: 1, Name: "account", Platform: service.PlatformAnthropic, Type: service.AccountTypeOAuth, Status: service.StatusActive,
		GroupIDs: []int64{101, 102}, Groups: []*service.Group{ordinary, composite},
		AccountGroups: []service.AccountGroup{
			{AccountID: 1, GroupID: 101, Priority: 1, Group: ordinary},
			{AccountID: 1, GroupID: 102, Priority: 2, Group: composite},
		},
	}}
	cfg := &config.Config{RunMode: config.RunModeSimple}
	h := &AccountHandler{adminService: stub, cfg: cfg}
	r := gin.New()
	r.PUT("/accounts/:id", h.Update)
	r.GET("/accounts/:id", h.GetByID)

	rec := simpleModeRequest(r, http.MethodPut, "/accounts/1", `{"name":"renamed","group_ids":[101]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{101, 102}, *stub.updated.GroupIDs)
	require.Equal(t, []int64{101, 102}, stub.accounts[0].GroupIDs)

	cfg.RunMode = config.RunModeStandard
	rec = simpleModeRequest(r, http.MethodGet, "/accounts/1", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var standardResponse struct {
		Data struct {
			GroupIDs []int64 `json:"group_ids"`
			Groups   []struct {
				ID       int64  `json:"id"`
				Platform string `json:"platform"`
			} `json:"groups"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &standardResponse))
	require.Equal(t, []int64{101, 102}, standardResponse.Data.GroupIDs)
	require.Len(t, standardResponse.Data.Groups, 2)
	require.Equal(t, service.PlatformComposite, standardResponse.Data.Groups[1].Platform)

	cfg.RunMode = config.RunModeSimple
	rec = simpleModeRequest(r, http.MethodPut, "/accounts/1", `{"group_ids":[]}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	require.Equal(t, []int64{102}, *stub.updated.GroupIDs)
	cfg.RunMode = config.RunModeStandard
	rec = simpleModeRequest(r, http.MethodGet, "/accounts/1", "")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var finalResponse struct {
		Data struct {
			GroupIDs []int64 `json:"group_ids"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &finalResponse))
	require.Equal(t, []int64{102}, finalResponse.Data.GroupIDs)
}
