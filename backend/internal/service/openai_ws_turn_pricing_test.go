package service

import (
	"context"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	coderws "github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Wei-Shaw/sub2api/internal/config"
	openaiwsv2 "github.com/Wei-Shaw/sub2api/internal/service/openai_ws_v2"
)

// v09T14Frame is one scripted WebSocket frame.
type v09T14Frame struct {
	msgType coderws.MessageType
	payload []byte
}

// v09T14FrameConn is an in-memory FrameConn. Reads and writes are delegated to
// test functions, so the test controls the exact order of client and upstream
// events without any network I/O.
type v09T14FrameConn struct {
	read  func(ctx context.Context) (coderws.MessageType, []byte, error)
	write func(ctx context.Context, msgType coderws.MessageType, payload []byte) error
}

func (c *v09T14FrameConn) ReadFrame(ctx context.Context) (coderws.MessageType, []byte, error) {
	return c.read(ctx)
}

func (c *v09T14FrameConn) WriteFrame(ctx context.Context, msgType coderws.MessageType, payload []byte) error {
	return c.write(ctx, msgType, payload)
}

func (c *v09T14FrameConn) Close() error { return nil }

// TestOpenAIWSTurnPricing_AC28_TwoTurnsAcrossBoundaryOnOneConnection covers
// V09-AC28: one passthrough WebSocket connection carries two turns, the first
// started at 17:59 and the second at 18:01 (Asia/Shanghai). The 18:00 boundary
// must price turn 1 at 2x and turn 2 at 1x, using each turn's own start time.
func TestOpenAIWSTurnPricing_AC28_TwoTurnsAcrossBoundaryOnOneConnection(t *testing.T) {
	t.Parallel()

	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)
	turn1Start := time.Date(2026, 12, 11, 17, 59, 0, 0, loc)
	turn2Start := time.Date(2026, 12, 11, 18, 1, 0, 0, loc)

	pricing := &ChannelModelPricing{TimePricing: &TimePricingConfig{
		Timezone: "Asia/Shanghai",
		Periods: []TimePricingPeriod{
			{StartMinute: 0, EndMinute: 1080, Multiplier: 2},
			{StartMinute: 1080, EndMinute: 1440, Multiplier: 1},
		},
	}}

	firstPayload := []byte(`{"type":"response.create","model":"gpt-5.3-codex","input":[]}`)
	secondPayload := []byte(`{"type":"response.create","model":"gpt-5.3-codex","input":[]}`)

	// Upstream: each response.create written upstream yields one created and one
	// completed event for that turn. Client: the second response.create is only
	// released after turn 1's terminal has been emitted downstream, so the
	// relay sees the turns in order on the same connection.
	turn1Done := make(chan struct{})
	var turnCount atomic.Int32
	upstreamFrames := make(chan v09T14Frame, 8)
	upstream := &v09T14FrameConn{
		read: func(ctx context.Context) (coderws.MessageType, []byte, error) {
			select {
			case <-ctx.Done():
				return coderws.MessageText, nil, ctx.Err()
			case frame := <-upstreamFrames:
				return frame.msgType, frame.payload, nil
			}
		},
		write: func(ctx context.Context, msgType coderws.MessageType, payload []byte) error {
			n := turnCount.Add(1)
			id := "resp_ac28_" + string(rune('0'+n))
			upstreamFrames <- v09T14Frame{coderws.MessageText, []byte(`{"type":"response.created","response":{"id":"` + id + `","status":"in_progress"}}`)}
			upstreamFrames <- v09T14Frame{coderws.MessageText, []byte(`{"type":"response.completed","response":{"id":"` + id + `","usage":{"input_tokens":2,"output_tokens":1}}}`)}
			return nil
		},
	}

	var clientReads atomic.Int32
	var turn2Released sync.Once
	client := &v09T14FrameConn{
		read: func(ctx context.Context) (coderws.MessageType, []byte, error) {
			if clientReads.Add(1) == 1 {
				select {
				case <-turn1Done:
					return coderws.MessageText, secondPayload, nil
				case <-ctx.Done():
					return coderws.MessageText, nil, ctx.Err()
				}
			}
			<-ctx.Done()
			return coderws.MessageText, nil, io.EOF
		},
		write: func(ctx context.Context, msgType coderws.MessageType, payload []byte) error {
			return nil
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	turns := make([]openaiwsv2.RelayTurnResult, 0, 2)
	starts := []time.Time{turn2Start}
	var startIdx atomic.Int32
	_, relayExit := openaiwsv2.Relay(ctx, client, upstream, firstPayload, openaiwsv2.RelayOptions{
		Now:                   func() time.Time { return turn1Start },
		FirstTurnStartedAt:    turn1Start,
		TakeNextTurnStartedAt: func() time.Time { return starts[startIdx.Add(1)-1] },
		OnTurnComplete: func(turn openaiwsv2.RelayTurnResult) {
			turns = append(turns, turn)
			if len(turns) == 1 {
				close(turn1Done)
			}
			if len(turns) == 2 {
				turn2Released.Do(cancel)
			}
		},
	})
	_ = relayExit

	require.Len(t, turns, 2, "both turns must be priced on the same connection")

	require.True(t, turns[0].RequestStartedAt.Equal(turn1Start), "turn 1 start: got %s", turns[0].RequestStartedAt)
	require.True(t, turns[1].RequestStartedAt.Equal(turn2Start), "turn 2 start: got %s", turns[1].RequestStartedAt)

	require.Equal(t, 2.0, pricing.MultiplierAt(turns[0].RequestStartedAt, ""), "turn 1 at 17:59 is in the 2x period")
	require.Equal(t, 1.0, pricing.MultiplierAt(turns[1].RequestStartedAt, ""), "turn 2 at 18:01 is in the 1x period")

	billing := NewBillingService(&config.Config{}, newStubPricingServiceFromJSON(t, `{
		"gpt-5.3-codex": {"input_cost_per_token": 0.001, "output_cost_per_token": 0.002}
	}`))
	pricing.Platform = PlatformOpenAI
	pricing.Models = []string{"gpt-5.3-codex"}
	pricing.BillingMode = BillingModeToken
	channel := Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{1}, ModelPricing: []ChannelModelPricing{*pricing}}
	channels := NewChannelService(&codexBridgeTestChannelRepo{saved: &channel}, nil, nil, nil)
	resolver := NewModelPricingResolver(channels, billing)
	groupID := int64(1)
	want := []float64{0.008, 0.004}
	for i, turn := range turns {
		cost, err := billing.CalculateCostUnified(CostInput{
			Ctx: context.Background(), Model: "gpt-5.3-codex", GroupID: &groupID,
			Tokens: UsageTokens{InputTokens: 2, OutputTokens: 1}, RateMultiplier: 1,
			RequestStartedAt: turn.RequestStartedAt, Resolver: resolver,
		})
		require.NoError(t, err)
		require.InDelta(t, want[i], cost.ActualCost, 1e-12, "turn %d actual billing", i+1)
	}
}

type delayedTurnPricingDialer struct{ *openAIWSQueueDialer }

func (d delayedTurnPricingDialer) Dial(ctx context.Context, url string, headers http.Header, proxy string) (openAIWSClientConn, int, http.Header, error) {
	time.Sleep(2 * time.Second)
	return d.openAIWSQueueDialer.Dial(ctx, url, headers, proxy)
}

func TestOpenAIWSTurnPricing_AC28_PassthroughRecordsEachTurnAtStart(t *testing.T) {
	for _, version := range []SalesPricingVersion{SalesPricingVersionLegacy, SalesPricingVersionV2} {
		t.Run(string(version), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const model = "gpt-5.4"
				const firstID, secondID = "resp_ac28_first", "resp_ac28_second"
				account := tierPathAPIKeyAccount(map[string]any{
					"openai_apikey_responses_websockets_v2_mode": OpenAIWSIngressModePassthrough,
				})
				svc := newTierPathPassthroughService(
					[][]byte{tierPathWSCompleted(firstID, "")},
					[][]byte{tierPathWSCompleted(secondID, "")},
				)
				queueDialer, ok := svc.openaiWSPassthroughDialer.(*openAIWSQueueDialer)
				require.True(t, ok)
				dialer := delayedTurnPricingDialer{queueDialer}
				svc.openaiWSPassthroughDialer = dialer
				group := &Group{ID: 1, Platform: PlatformOpenAI, RateMultiplier: 1}
				user := &User{ID: 1}
				key := &APIKey{ID: 1, GroupID: &group.ID, Group: group, User: user}
				inputPrice, outputPrice := 0.001, 0.002
				channel := &Channel{ID: 1, Status: StatusActive, GroupIDs: []int64{group.ID}, ModelPricing: []ChannelModelPricing{{
					Platform: PlatformOpenAI, Models: []string{model}, BillingMode: BillingModeToken,
					InputPrice: &inputPrice, OutputPrice: &outputPrice,
					TimePricing: &TimePricingConfig{Timezone: "Asia/Shanghai", Periods: []TimePricingPeriod{
						{StartMinute: 9 * 60, EndMinute: 18 * 60, Multiplier: 2},
					}},
				}}}
				usageRepo := &openAIRecordUsageLogRepoStub{inserted: true}
				billingRepo := &openAIRecordUsageBillingRepoStub{}
				svc.usageLogRepo = usageRepo
				svc.usageBillingRepo = billingRepo
				svc.deferredService = &DeferredService{}
				svc.userGroupRateResolver = &userGroupRateResolver{}
				svc.billingService = NewBillingService(svc.cfg, nil)
				svc.channelService = NewChannelService(&codexBridgeTestChannelRepo{saved: channel}, nil, nil, nil)
				svc.resolver = NewModelPricingResolver(svc.channelService, svc.billingService)
				svc.settingService = &SettingService{settingRepo: &salesPricingSettingRepoStub{values: map[string]string{
					SettingKeySalesPricingVersion: string(version),
				}}}

				// Dialing the fake upstream advances the clock past the cutoff before
				// the first turn completes. Both turns settle outside the peak period.
				loc, err := time.LoadLocation("Asia/Shanghai")
				require.NoError(t, err)
				firstStart := time.Date(2000, 1, 1, 17, 59, 59, 0, loc)
				secondStart := firstStart.Add(2 * time.Second)
				time.Sleep(time.Until(firstStart))
				turns := runTierPathIngress(t, svc, account, []string{
					tierPathCreateRequest("", ""),
					tierPathCreateRequest("", firstID),
				})
				require.Len(t, turns, 2)

				for i, turn := range []struct {
					id     string
					start  time.Time
					charge float64
				}{
					{firstID, firstStart, 6},
					{secondID, secondStart, 3},
				} {
					result := turns[i]
					require.True(t, turn.start.Equal(result.RequestStartedAt), "start time for %s: %v", turn.id, result.RequestStartedAt)
					require.NoError(t, svc.RecordUsage(context.Background(), &OpenAIRecordUsageInput{Result: result, APIKey: key, User: user, Account: account}))
					require.Equal(t, turn.id, billingRepo.lastCmd.RequestID)
					assert.InDelta(t, turn.charge, billingRepo.lastCmd.BalanceCost, 1e-12, "balance charge for %s", turn.id)
					require.Equal(t, turn.id, usageRepo.lastLog.RequestID)
					assert.InDelta(t, turn.charge, usageRepo.lastLog.ActualCost, 1e-12, "logged charge for %s", turn.id)
					require.Equal(t, string(version), *usageRepo.lastLog.SalesPricingVersion)
				}
				require.Equal(t, 2, billingRepo.calls)
				require.Equal(t, 2, usageRepo.calls)
				require.Equal(t, 1, dialer.DialCount())
			})
		})
	}
}
