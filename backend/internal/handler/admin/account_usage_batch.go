package admin

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type batchAccountUsageRequest struct {
	AccountIDs []int64 `json:"account_ids"`
	Force      bool    `json:"force"`
}

// GetBatchUsage returns usage and item failures for configured accounts.
// POST /api/v1/admin/accounts/usage/batch
func (h *AccountHandler) GetBatchUsage(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
	decoder := json.NewDecoder(c.Request.Body)
	var req batchAccountUsageRequest
	err := decoder.Decode(&req)
	if err == nil {
		var extra json.RawMessage
		err = decoder.Decode(&extra)
		if err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("unexpected trailing JSON")
		}
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		response.Error(c, http.StatusRequestEntityTooLarge, "Usage batch request is too large")
		return
	case err != nil, req.AccountIDs == nil, len(req.AccountIDs) > service.MaxAccountUsageBatchIDs:
		response.BadRequest(c, "Provide up to 100 account IDs")
		return
	}
	if h.accountUsageService == nil {
		response.Error(c, http.StatusServiceUnavailable, "Account usage service is unavailable")
		return
	}
	usage, failures, err := h.accountUsageService.GetUsageBatch(c.Request.Context(), req.AccountIDs, req.Force)
	if err != nil {
		response.ErrorFrom(c, err)
		return
	}
	response.Success(c, gin.H{"usage": usage, "errors": failures})
}
