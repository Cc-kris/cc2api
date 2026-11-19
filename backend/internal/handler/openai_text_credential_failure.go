package handler

import (
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

func grokCredentialStopsFailover(failure *service.UpstreamFailoverError) bool {
	return failure.IsCredentialFailure() &&
		(failure.Scope != service.GatewayFailureScopeAccount || !failure.ShouldRetryNextAccount())
}

// The credential stage has no inference status or response to pass through.
// In an already-started stream the protocol envelope is still emitted, but Ops
// needs a failure marker because the HTTP status can no longer be changed.
func writeGrokCredentialFailure(c *gin.Context, streamStarted bool, write func(*gin.Context, int, string, string, bool)) {
	if c.Request.Context().Err() != nil {
		return
	}
	const errType = "upstream_error"
	const status = http.StatusServiceUnavailable
	const message = service.GrokCredentialUnavailableClientMessage
	streamStarted = streamStarted || c.Writer.Written()
	if streamStarted {
		service.MarkOpsStreamFailure(c, errType, string(service.GatewayFailureStageAccountAuth), message, status)
	}
	write(c, status, errType, message, streamStarted)
}
