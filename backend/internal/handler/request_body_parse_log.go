package handler

import (
	"encoding/json"
	"errors"

	"github.com/Wei-Shaw/sub2api/internal/service"
	"go.uber.org/zap"
)

// logRequestBodyParseFailure records metadata only: both body excerpts and
// raw parser errors can contain request data. A nil error means the caller
// already found invalid JSON and needs its diagnostic offset derived here.
func logRequestBodyParseFailure(reqLog *zap.Logger, body []byte, err error) {
	if reqLog == nil {
		return
	}
	kind := "validation_failed"
	if err == nil {
		kind = "invalid_json"
		err = service.DescribeInvalidJSON(body)
	}

	var syntaxErr *json.SyntaxError
	fields := []zap.Field{zap.Int("body_len", len(body))}
	if errors.As(err, &syntaxErr) && syntaxErr != nil {
		kind = "invalid_json"
		fields = append(fields, zap.Int64("error_offset", syntaxErr.Offset))
	}
	reqLog.Warn("parse request body failed", append(fields, zap.String("error_kind", kind))...)
}
