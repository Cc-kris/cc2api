package service

import "context"

type alphaSearchGroupContextKey struct{}

// SelectAlphaSearchAccount uses the OpenAI scheduler without reading or writing
// Responses stickiness. Search still obeys channel, model and capacity policies.
func (s *OpenAIGatewayService) SelectAlphaSearchAccount(ctx context.Context, groupID *int64, model string, excluded map[int64]struct{}) (*AccountSelectionResult, error) {
	if groupID == nil || *groupID <= 0 {
		return nil, ErrNoAvailableAccounts
	}
	ctx = context.WithValue(ctx, alphaSearchGroupContextKey{}, *groupID)
	selection, _, err := s.selectAccountWithScheduler(ctx, OpenAIAccountScheduleRequest{GroupID: groupID, RequestedModel: model, ExcludedIDs: excluded, RequiredTransport: OpenAIUpstreamTransportHTTPSSE, RequiredCapability: OpenAIEndpointCapabilityAlphaSearch})
	if err != nil || selection == nil || s.alphaSearchSelectionAllows(ctx, selection.Account) {
		return selection, err
	}
	if selection.ReleaseFunc != nil {
		selection.ReleaseFunc()
	}
	return nil, ErrNoAvailableAccounts
}

func (s *OpenAIGatewayService) alphaSearchSelectionAllows(ctx context.Context, account *Account) bool {
	groupID, required := ctx.Value(alphaSearchGroupContextKey{}).(int64)
	return !required || (account != nil && account.IsOpenAI() &&
		account.SupportsOpenAIEndpointCapability(OpenAIEndpointCapabilityAlphaSearch) &&
		s.openAIAccountMatchesCurrentGroup(ctx, account, &groupID))
}

func (s *OpenAIGatewayService) filterAlphaSearchAccounts(ctx context.Context, accounts []Account) []Account {
	if _, required := ctx.Value(alphaSearchGroupContextKey{}).(int64); !required {
		return accounts
	}
	// Scheduler buckets are read-only views. Do not filter the shared slice in place.
	filtered := make([]Account, 0, len(accounts))
	for i := range accounts {
		if s.alphaSearchSelectionAllows(ctx, &accounts[i]) {
			filtered = append(filtered, accounts[i])
		}
	}
	return filtered
}
