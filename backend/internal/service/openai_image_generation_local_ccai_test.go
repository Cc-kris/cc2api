package service

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

// V07-AC40 (L1): a bare image_generation tool declaration is a capability
// advertisement, not an explicit image request.
func TestIsImageGenerationPermissionIntentIgnoresToolDeclarationOnly(t *testing.T) {
	tests := []struct {
		name string
		body []byte
		want bool
	}{
		{
			name: "codex desktop capability declaration only",
			body: []byte(`{"model":"gpt-5.4","input":"write code","tools":[{"type":"image_generation"},{"type":"function","name":"shell"}]}`),
			want: false,
		},
		{
			name: "explicit image tool choice",
			body: []byte(`{"model":"gpt-5.4","input":"draw","tools":[{"type":"image_generation"}],"tool_choice":{"type":"image_generation"}}`),
			want: true,
		},
		{
			name: "image model",
			body: []byte(`{"model":"gpt-image-2","input":"draw"}`),
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, IsImageGenerationPermissionIntent("/v1/responses", "gpt-5.4", tt.body))
		})
	}
}

// V07-AC41 (L2): image requests must not be scheduled onto accounts whose
// account-level mapping resolves to a known text model.
func TestOpenAIAccountSchedulerRejectsImageRequestMappedToText(t *testing.T) {
	scheduler := &defaultOpenAIAccountScheduler{}
	account := &Account{
		ID:       75,
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"model_mapping": map[string]any{"gpt-*": "gpt-5.5"},
		},
	}
	require.False(t, scheduler.isAccountRequestCompatible(context.Background(), account, OpenAIAccountScheduleRequest{
		RequestedModel:          "gpt-image-2",
		RequiredImageCapability: OpenAIImagesCapabilityNative,
	}))

	account.Credentials = map[string]any{
		"model_mapping": map[string]any{"gpt-image-2": "gpt-image-2"},
	}
	require.True(t, scheduler.isAccountRequestCompatible(context.Background(), account, OpenAIAccountScheduleRequest{
		RequestedModel:          "gpt-image-2",
		RequiredImageCapability: OpenAIImagesCapabilityNative,
	}))
}

// V07-AC41 (L2): the same mapped-to-text rejection at the account predicate.
func TestAccountSupportsOpenAIImageRequestRejectsAPIKeyTextMapping(t *testing.T) {
	apiKeyAccount := &Account{
		Platform: PlatformOpenAI,
		Type:     AccountTypeAPIKey,
		Credentials: map[string]any{
			"model_mapping": map[string]any{"gpt-*": "gpt-5.5"},
		},
	}
	require.False(t, apiKeyAccount.SupportsOpenAIImageRequest(OpenAIImagesCapabilityNative, "gpt-image-2"))

	apiKeyAccount.Credentials = map[string]any{
		"model_mapping": map[string]any{"gpt-image-2": "gpt-image-2"},
	}
	require.True(t, apiKeyAccount.SupportsOpenAIImageRequest(OpenAIImagesCapabilityNative, "gpt-image-2"))

	oauthAccount := &Account{Platform: PlatformOpenAI, Type: AccountTypeOAuth}
	require.True(t, oauthAccount.SupportsOpenAIImageRequest(OpenAIImagesCapabilityBasic, "gpt-image-2"))
}

// V07-AC42 (L3): the channel-owned text orchestrator group is parsed from
// numeric, float and string feature values.
func TestChannelCodexImageGenerationOrchestratorGroupID(t *testing.T) {
	channel := &Channel{FeaturesConfig: map[string]any{
		featureKeyCodexImageGenerationBridge: map[string]any{
			PlatformOpenAI:          true,
			"orchestrator_group_id": float64(7),
		},
	}}
	require.NotNil(t, channel.CodexImageGenerationOrchestratorGroupID())
	require.Equal(t, int64(7), *channel.CodexImageGenerationOrchestratorGroupID())

	channel.FeaturesConfig[featureKeyCodexImageGenerationBridge] = map[string]any{
		PlatformOpenAI:          true,
		"orchestrator_group_id": "14",
	}
	require.NotNil(t, channel.CodexImageGenerationOrchestratorGroupID())
	require.Equal(t, int64(14), *channel.CodexImageGenerationOrchestratorGroupID())
}

// V07-AC42 (L3): the local imagegen extension dispatch rewrites the namespace
// tool to the local function and leaves continuation turns untouched.
func TestPrepareCodexImageGenerationExtensionDispatch(t *testing.T) {
	body := []byte(`{"model":"gpt-5.6-terra","instructions":"base","tools":[{"type":"namespace","name":"image_gen","tools":[{"type":"function","name":"imagegen"}]}]}`)
	updated, changed, err := PrepareCodexImageGenerationExtensionDispatch(body)
	require.NoError(t, err)
	require.True(t, changed)
	require.Contains(t, gjson.GetBytes(updated, "instructions").String(), "Call imagegen exactly once")
	require.Equal(t, "function", gjson.GetBytes(updated, "tools.0.type").String())
	require.Equal(t, "imagegen", gjson.GetBytes(updated, "tools.0.name").String())
	require.Equal(t, "auto", gjson.GetBytes(updated, "tool_choice").String())

	continuation := []byte(`{"model":"gpt-5.6-terra","tools":[{"type":"namespace","name":"image_gen","tools":[{"type":"function","name":"imagegen"}]}],"input":[{"type":"function_call_output","call_id":"call_1","output":[{"type":"input_image","image_url":"data:image/png;base64,AAAA"},{"type":"input_text","text":"saved"}]}]}`)
	require.True(t, IsCodexImageGenerationExtensionContinuation(continuation))
	updated, changed, err = PrepareCodexImageGenerationExtensionDispatch(continuation)
	require.NoError(t, err)
	require.True(t, changed)
	require.False(t, gjson.GetBytes(updated, "tools").Exists())
	require.False(t, gjson.GetBytes(updated, "tool_choice").Exists())
	require.False(t, gjson.GetBytes(updated, "instructions").Exists())
}

// codexBridgeTestChannelRepo implements only the repository calls exercised by
// Create/Update validation; the embedded interface supplies the rest.
type codexBridgeTestChannelRepo struct {
	ChannelRepository
	saved             *Channel
	existingChannelID int64
}

func (r *codexBridgeTestChannelRepo) ExistsByName(context.Context, string) (bool, error) {
	return false, nil
}

func (r *codexBridgeTestChannelRepo) ExistsByNameExcluding(context.Context, string, int64) (bool, error) {
	return false, nil
}

func (r *codexBridgeTestChannelRepo) GetGroupsInOtherChannels(context.Context, int64, []int64) ([]int64, error) {
	return nil, nil
}

func (r *codexBridgeTestChannelRepo) GetChannelIDByGroupID(context.Context, int64) (int64, error) {
	return r.existingChannelID, nil
}

func (r *codexBridgeTestChannelRepo) ListAll(context.Context) ([]Channel, error) {
	if r.saved == nil {
		return nil, nil
	}
	return []Channel{*r.saved.Clone()}, nil
}

func (r *codexBridgeTestChannelRepo) GetGroupPlatforms(_ context.Context, groupIDs []int64) (map[int64]string, error) {
	platforms := make(map[int64]string, len(groupIDs))
	for _, groupID := range groupIDs {
		platforms[groupID] = PlatformOpenAI
	}
	return platforms, nil
}

func (r *codexBridgeTestChannelRepo) Create(_ context.Context, channel *Channel) error {
	channel.ID = 1
	r.saved = channel
	return nil
}

func (r *codexBridgeTestChannelRepo) Update(_ context.Context, channel *Channel) error {
	r.saved = channel
	return nil
}

func (r *codexBridgeTestChannelRepo) GetByID(context.Context, int64) (*Channel, error) {
	if r.saved == nil {
		return nil, ErrChannelNotFound
	}
	return r.saved.Clone(), nil
}

type codexBridgeTestGroupRepo struct {
	GroupRepository
	group *Group
}

func (r *codexBridgeTestGroupRepo) GetByIDLite(context.Context, int64) (*Group, error) {
	return r.group, nil
}

func codexBridgeFeatures(orchestrator any) map[string]any {
	bridge := map[string]any{PlatformOpenAI: true}
	if orchestrator != nil {
		bridge["orchestrator_group_id"] = orchestrator
	}
	return map[string]any{featureKeyCodexImageGenerationBridge: bridge}
}

var codexBridgeTestMapping = map[string]map[string]string{
	PlatformOpenAI: {"gpt-*": "gpt-image-2"},
}

func newCodexBridgeValidationService(group *Group, existingChannelID int64) (*ChannelService, *codexBridgeTestChannelRepo) {
	repo := &codexBridgeTestChannelRepo{existingChannelID: existingChannelID}
	svc := NewChannelService(repo, &codexBridgeTestGroupRepo{group: group}, nil, nil)
	return svc, repo
}

// V07-AC42 (L3): Create rejects incomplete or cross-owned orchestrator groups.
func TestCreate_ValidatesChannelOwnedCodexImageBridge(t *testing.T) {
	activeTextOnly := func() *Group {
		return &Group{ID: 7, Platform: PlatformOpenAI, Status: StatusActive}
	}

	t.Run("accepts active text-only OpenAI orchestrator group", func(t *testing.T) {
		svc, _ := newCodexBridgeValidationService(activeTextOnly(), 0)
		channel, err := svc.Create(t.Context(), &CreateChannelInput{
			Name: "image", GroupIDs: []int64{14},
			FeaturesConfig: codexBridgeFeatures(7), ModelMapping: codexBridgeTestMapping,
		})
		require.NoError(t, err)
		require.NotNil(t, channel.CodexImageGenerationOrchestratorGroupID())
		require.Equal(t, int64(7), *channel.CodexImageGenerationOrchestratorGroupID())
	})

	t.Run("rejects missing orchestrator group", func(t *testing.T) {
		svc, _ := newCodexBridgeValidationService(activeTextOnly(), 0)
		_, err := svc.Create(t.Context(), &CreateChannelInput{
			Name: "image", GroupIDs: []int64{14},
			FeaturesConfig: codexBridgeFeatures(nil), ModelMapping: codexBridgeTestMapping,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "orchestrator_group_id")
	})

	t.Run("rejects orchestrator group owned by the image channel", func(t *testing.T) {
		svc, _ := newCodexBridgeValidationService(activeTextOnly(), 0)
		_, err := svc.Create(t.Context(), &CreateChannelInput{
			Name: "image", GroupIDs: []int64{7, 14},
			FeaturesConfig: codexBridgeFeatures(7), ModelMapping: codexBridgeTestMapping,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "cannot belong to the image channel")
	})

	t.Run("rejects image-capable orchestrator group", func(t *testing.T) {
		imageCapable := activeTextOnly()
		imageCapable.AllowImageGeneration = true
		svc, _ := newCodexBridgeValidationService(imageCapable, 0)
		_, err := svc.Create(t.Context(), &CreateChannelInput{
			Name: "image", GroupIDs: []int64{14},
			FeaturesConfig: codexBridgeFeatures(7), ModelMapping: codexBridgeTestMapping,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "text-only")
	})

	t.Run("rejects orchestrator group owned by another channel", func(t *testing.T) {
		svc, _ := newCodexBridgeValidationService(activeTextOnly(), 99)
		_, err := svc.Create(t.Context(), &CreateChannelInput{
			Name: "image", GroupIDs: []int64{14},
			FeaturesConfig: codexBridgeFeatures(7), ModelMapping: codexBridgeTestMapping,
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "another channel")
	})
}

// V07-AC42 (L3): Update revalidates the orchestrator group, accepting the
// channel's own group and rejecting an image-capable one.
func TestUpdate_ValidatesChannelOwnedCodexImageBridge(t *testing.T) {
	newSaved := func() *Channel {
		return &Channel{
			ID: 1, Name: "image", Status: StatusActive, GroupIDs: []int64{14},
			ModelMapping: codexBridgeTestMapping, FeaturesConfig: codexBridgeFeatures(7),
		}
	}

	t.Run("accepts active text-only OpenAI orchestrator group", func(t *testing.T) {
		svc, repo := newCodexBridgeValidationService(&Group{ID: 7, Platform: PlatformOpenAI, Status: StatusActive}, 1)
		repo.saved = newSaved()
		updated, err := svc.Update(t.Context(), 1, &UpdateChannelInput{
			FeaturesConfig: codexBridgeFeatures(7),
		})
		require.NoError(t, err)
		require.NotNil(t, updated)
		require.Equal(t, int64(7), *updated.CodexImageGenerationOrchestratorGroupID())
	})

	t.Run("rejects image-capable orchestrator group", func(t *testing.T) {
		svc, repo := newCodexBridgeValidationService(&Group{ID: 7, Platform: PlatformOpenAI, Status: StatusActive, AllowImageGeneration: true}, 1)
		repo.saved = newSaved()
		_, err := svc.Update(t.Context(), 1, &UpdateChannelInput{
			FeaturesConfig: codexBridgeFeatures(7),
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "text-only")
	})
}
