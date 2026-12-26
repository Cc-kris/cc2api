package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/pkg/adminaccess"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type simpleModeGroupReference struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
}

func (h *AccountHandler) isSimpleMode() bool {
	return h.cfg != nil && h.cfg.RunMode == config.RunModeSimple
}

func simpleModeServiceGroupRefs(a *service.Account) ([]simpleModeGroupReference, []int64) {
	var refs []simpleModeGroupReference
	var ids []int64
	for _, g := range a.Groups {
		if g != nil && g.Platform != service.PlatformComposite {
			refs = append(refs, simpleModeGroupReference{g.ID, g.Name, g.Platform})
			ids = append(ids, g.ID)
		}
	}
	return refs, ids
}

func (h *AccountHandler) validateSimpleModeNewGroupIDs(ctx context.Context, account *service.Account, requested []int64) error {
	seen := make(map[int64]struct{}, len(account.GroupIDs)+len(requested))
	for _, id := range account.GroupIDs {
		seen[id] = struct{}{}
	}
	for _, group := range account.Groups {
		if group != nil {
			seen[group.ID] = struct{}{}
		}
	}
	for _, binding := range account.AccountGroups {
		seen[binding.GroupID] = struct{}{}
	}

	for _, id := range requested {
		if _, ok := seen[id]; ok {
			continue
		}
		// GetGroup excludes soft-deleted groups. Report all hidden IDs alike.
		if id > 0 {
			group, err := h.adminService.GetGroup(ctx, id)
			if err == nil && group != nil && group.ID == id && group.Platform != service.PlatformComposite {
				seen[id] = struct{}{}
				continue
			}
			if code := infraerrors.Code(err); err != nil && code != http.StatusNotFound && code != http.StatusForbidden {
				return err
			}
		}
		return infraerrors.BadRequest("INVALID_SIMPLE_MODE_GROUP", fmt.Sprintf("group_ids: %d must identify a visible non-composite group in simple mode", id))
	}
	return nil
}

func preserveSimpleModeCompositeGroupIDs(account *service.Account, requested *[]int64) *[]int64 {
	if account == nil || requested == nil {
		return requested
	}

	compositeIDs := make(map[int64]struct{})
	for _, group := range account.Groups {
		if group != nil && group.Platform == service.PlatformComposite {
			compositeIDs[group.ID] = struct{}{}
		}
	}
	for _, accountGroup := range account.AccountGroups {
		if accountGroup.Group != nil && accountGroup.Group.Platform == service.PlatformComposite {
			compositeIDs[accountGroup.GroupID] = struct{}{}
		}
	}

	merged := make([]int64, 0, len(*requested)+len(compositeIDs))
	seen := make(map[int64]struct{}, len(merged)+len(compositeIDs))
	for _, groupID := range *requested {
		if _, isHiddenComposite := compositeIDs[groupID]; isHiddenComposite {
			continue
		}
		if _, exists := seen[groupID]; exists {
			continue
		}
		seen[groupID] = struct{}{}
		merged = append(merged, groupID)
	}
	appendComposite := func(groupID int64) {
		if _, isComposite := compositeIDs[groupID]; !isComposite {
			return
		}
		if _, exists := seen[groupID]; exists {
			return
		}
		seen[groupID] = struct{}{}
		merged = append(merged, groupID)
	}
	for _, groupID := range account.GroupIDs {
		appendComposite(groupID)
	}
	for _, group := range account.Groups {
		if group != nil {
			appendComposite(group.ID)
		}
	}
	for _, accountGroup := range account.AccountGroups {
		appendComposite(accountGroup.GroupID)
	}
	return &merged
}

func (a AccountWithConcurrency) MarshalJSON() ([]byte, error) {
	type alias AccountWithConcurrency
	if !a.simpleMode || a.Account == nil {
		return json.Marshal(alias(a))
	}
	base := *a.Account
	base.AccountGroups = nil
	base.GroupIDs = nil
	var refs []simpleModeGroupReference
	for _, g := range base.Groups {
		if g != nil && g.Platform != service.PlatformComposite {
			refs = append(refs, simpleModeGroupReference{g.ID, g.Name, g.Platform})
			base.GroupIDs = append(base.GroupIDs, g.ID)
		}
	}
	base.Groups = nil
	a.Account = &base
	return json.Marshal(struct {
		alias
		Groups []simpleModeGroupReference `json:"groups,omitempty"`
	}{alias: alias(a), Groups: refs})
}

func (h *AccountHandler) scopedAccountResponse(a *service.Account, policy adminaccess.Policy) gin.H {
	out := scopedAdminAccountDTO(a, policy)
	if h.isSimpleMode() {
		resource := adminaccess.Account{ID: a.ID, Type: a.Type, Platform: a.Platform, GroupIDs: a.GroupIDs}
		refs, _ := simpleModeServiceGroupRefs(a)
		allowed := make([]simpleModeGroupReference, 0, len(refs))
		ids := make([]int64, 0, len(refs))
		for _, ref := range refs {
			if policy.AllowsGroup("accounts.read", resource, ref.ID) {
				allowed = append(allowed, ref)
				ids = append(ids, ref.ID)
			}
		}
		out["groups"], out["group_ids"] = allowed, ids
	}
	return out
}
