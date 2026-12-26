package admin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/handler/dto"
	"github.com/Wei-Shaw/sub2api/internal/service"
)

func TestPageHasOpenAIAccount(t *testing.T) {
	t.Parallel()

	if pageHasOpenAIAccount(nil) {
		t.Fatal("empty page must not report an OpenAI account")
	}
	anthropicOnly := []service.Account{{ID: 1, Platform: service.PlatformAnthropic}}
	if pageHasOpenAIAccount(anthropicOnly) {
		t.Fatal("page without OpenAI accounts must not enable scheduler scores")
	}
	mixed := []service.Account{
		{ID: 1, Platform: service.PlatformAnthropic},
		{ID: 2, Platform: service.PlatformOpenAI},
	}
	if !pageHasOpenAIAccount(mixed) {
		t.Fatal("page with one OpenAI account must enable scheduler scores")
	}
}

func syntheticLiteAccount(id int64, name string, secret string) service.Account {
	return service.Account{
		ID:          id,
		Name:        name,
		Platform:    service.PlatformOpenAI,
		Type:        service.AccountTypeOAuth,
		Status:      service.StatusActive,
		Credentials: map[string]any{"access_token": secret, "email": "synthetic@example.invalid"},
		GroupIDs:    []int64{1, 2},
	}
}

func TestAccountListItemOmitsCredentialsAndGroupGraph(t *testing.T) {
	t.Parallel()

	account := syntheticLiteAccount(7, "synthetic-account", "synthetic-secret-value")
	account.Groups = []*service.Group{{ID: 1, Name: "synthetic-group-a"}}
	account.AccountGroups = []service.AccountGroup{{AccountID: 7, GroupID: 1}}

	raw, err := json.Marshal(AccountListItemWithConcurrency{AccountListItem: dto.AccountListItemFromService(&account)})
	if err != nil {
		t.Fatalf("marshal lite row: %v", err)
	}
	body := string(raw)
	for _, key := range []string{`"credentials"`, `"credentials_status"`, `"groups"`, `"account_groups"`, "synthetic-secret-value"} {
		if strings.Contains(body, key) {
			t.Fatalf("lite JSON must not contain %s: %s", key, body)
		}
	}
	if !strings.Contains(body, `"group_ids":[1,2]`) {
		t.Fatalf("lite JSON must keep group ids for client-side names: %s", body)
	}
	if !strings.Contains(body, `"name":"synthetic-account"`) {
		t.Fatalf("lite JSON must keep core account fields: %s", body)
	}
}

func TestBuildLiteAccountListRowsOmitsUnrequestedSchedulerScores(t *testing.T) {
	t.Parallel()

	accounts := []service.Account{syntheticLiteAccount(3, "synthetic-openai", "x")}
	rows := buildLiteAccountListRows(accounts, nil, nil, nil, nil, nil)
	if len(rows) != 1 {
		t.Fatalf("expected one row, got %d", len(rows))
	}
	if rows[0].SchedulerScores != nil {
		t.Fatal("scheduler scores must be absent when none were requested")
	}
	raw, err := json.Marshal(rows[0])
	if err != nil {
		t.Fatalf("marshal row: %v", err)
	}
	if strings.Contains(string(raw), `"scheduler_scores"`) {
		t.Fatalf("scheduler_scores key must be omitted: %s", raw)
	}
}

func TestAccountsListETagFollowsLiteContentOnly(t *testing.T) {
	t.Parallel()

	etagFor := func(accounts []service.Account) string {
		rows := buildLiteAccountListRows(accounts, nil, nil, nil, nil, nil)
		return buildAccountsListETag(rows, 1, 1, 20, "", "", "", "", true)
	}

	base := []service.Account{syntheticLiteAccount(9, "synthetic", "secret-a")}
	rotated := []service.Account{syntheticLiteAccount(9, "synthetic", "secret-b")}
	if etagFor(base) == "" || etagFor(base) != etagFor(rotated) {
		t.Fatal("lite ETag must ignore credentials that the lite row does not return")
	}

	renamed := []service.Account{syntheticLiteAccount(9, "renamed", "secret-a")}
	if etagFor(base) == etagFor(renamed) {
		t.Fatal("lite ETag must change when returned row content changes")
	}
}
