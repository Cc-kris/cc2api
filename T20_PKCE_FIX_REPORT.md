# T20 PKCE Test Correction Report

## Task
Complete focused test correction for `TestGrokOAuthHandlerPKCEChallengeVerifierBinding` in worktree `/Users/mac/Documents/Dev/sub2apis-v06-v0317`.

## Issue Found
The test was sending invalid `verifier` fields in the `/oauth/exchange` request payload, expecting the handler to validate client-provided verifiers against stored PKCE challenges. However:

1. **GrokExchangeCodeRequest** handler struct does NOT have a `Verifier` field
2. **GrokOAuthService.ExchangeCode** uses `session.CodeVerifier` from server-side storage, not from request input
3. The PKCE contract states: code_challenge is embedded in auth_url and stored server-side; verifier is never sent by client

## Production Logic Verified
✓ No defects found in production code
✓ Design is correct: PKCE verifier generated server-side during auth-url generation, used server-side during exchange
✓ Handler contract is correct: no verifier field in request

## Changes Made
**File: `backend/internal/handler/admin/grok_oauth_boundary_test.go`**

### Removed Invalid Test Code
- Removed invalid exchange attempt with client-provided verifier (lines 470-498)
- Deleted `wrongVerifierBody` with non-existent `"verifier"` field
- Deleted assertions expecting validation failure (would never happen)
- Deleted `correctVerifier` with client-provided verifier

### Added Corrected Test Code
- Valid exchange with only session_id/code/state (server uses stored CodeVerifier)
  - Request payload contains no verifier field
  - Validates successful exchange with server-side PKCE
  - Confirms upstream called exactly once
- Replay protection test
  - Same request reused
  - Session consumed, cannot be replayed
  - Verifies isolation across sessions

## Test Results

### Pass: TestGrokOAuthHandlerPKCEChallengeVerifierBinding
```
=== RUN   TestGrokOAuthHandlerPKCEChallengeVerifierBinding
--- PASS: TestGrokOAuthHandlerPKCEChallengeVerifierBinding (0.00s)
PASS
ok  	github.com/Wei-Shaw/sub2api/internal/handler/admin	1.060s
```

### Pass: Race Detector
```
go test -race -run TestGrokOAuthHandlerPKCEChallengeVerifierBinding -v ./internal/handler/admin
=== RUN   TestGrokOAuthHandlerPKCEChallengeVerifierBinding
--- PASS: TestGrokOAuthHandlerPKCEChallengeVerifierBinding (0.00s)
PASS
ok  	github.com/Wei-Shaw/sub2api/internal/handler/admin	1.788s
```

### Pass: go vet
```
✓ no vet issues in grok_oauth_boundary_test.go
```

### Pass: gofmt
```
✓ gofmt applied
```

### Pass: Network-Denied Offline Execution
```
Test runs successfully with network firewall disabled (fully offline, all fixtures)
```

### Pass: No Regressions
All three OAuth boundary tests pass:
- TestGrokOAuthHandlerNilClientFailsClosedAcrossAllFourEntrypoints
- TestGrokOAuthHandlerExchangeCodeValidatesBeforeConsumingAndSetsNoStore
- TestGrokOAuthHandlerPKCEChallengeVerifierBinding

## Verification Complete
✓ Test contract now matches actual handler/service contract
✓ PKCE behavior correctly validated through authorization URL and session lifecycle
✓ No upstream calls on failed/replayed sessions
✓ All verification gates pass: gofmt, race, vet, offline execution
✓ Production logic unchanged (no defects found)
✓ No concurrent worker files modified
