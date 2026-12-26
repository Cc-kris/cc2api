package dto

import (
	"encoding/json"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/require"
)

// TestGroupMapperHidesProfitFromUsers covers V09-AC22: the user-facing group DTO
// must not expose profit control configuration. Admin responses keep the fields.
func TestGroupMapperHidesProfitFromUsers(t *testing.T) {
	group := &service.Group{
		ID:                   7,
		Name:                 "default",
		Platform:             "openai",
		ProfitControlEnabled: true,
		ProfitMinMargin:      0.3,
		ProfitSafetyBuffer:   0.05,
	}

	userJSON, err := json.Marshal(GroupFromService(group))
	require.NoError(t, err)
	var userFields map[string]any
	require.NoError(t, json.Unmarshal(userJSON, &userFields))
	for _, key := range []string{"profit_control_enabled", "profit_min_margin", "profit_safety_buffer"} {
		_, present := userFields[key]
		require.False(t, present, "user group response must not contain %s", key)
	}

	adminJSON, err := json.Marshal(GroupFromServiceAdmin(group))
	require.NoError(t, err)
	var adminFields map[string]any
	require.NoError(t, json.Unmarshal(adminJSON, &adminFields))
	require.Equal(t, true, adminFields["profit_control_enabled"])
	require.Equal(t, 0.3, adminFields["profit_min_margin"])
	require.Equal(t, 0.05, adminFields["profit_safety_buffer"])
}
