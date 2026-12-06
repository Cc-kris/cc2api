package handler

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

// 回归：multipart 请求体（含奇数个双引号的图片数据）必须原样通过，
// 不做 JSON 宽容规范化（曾被转义 CRLF 导致 "read multipart field image: unexpected EOF"）。
func TestReadRequestBodyWithDiagnostics_multipart_body_untouched(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte("--BOUND\r\nContent-Disposition: form-data; name=\"image\"; filename=\"a.png\"\r\n" +
		"Content-Type: image/png\r\n\r\n\x89PNG\r\n\x1a\nA\"B\r\n--BOUND--\r\n")
	req := httptest.NewRequest("POST", "/v1/images/edits", bytes.NewReader(body))
	req.Header.Set("Content-Type", "multipart/form-data; boundary=BOUND")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req

	got, err := readRequestBodyWithDiagnostics(c)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("multipart body was rewritten: %d -> %d bytes", len(body), len(got))
	}
}

// 混合大小写 Content-Type（Multipart/Form-Data）下，含奇数引号与 CRLF 的伪 PNG
// 同样必须在 JSON 规范化判定前被识别为 multipart，字节完全原样返回。
func TestReadRequestBodyWithDiagnostics_mixed_case_multipart_body_untouched(t *testing.T) {
	gin.SetMode(gin.TestMode)
	body := []byte("--BOUND\r\nContent-Disposition: form-data; name=\"image\"; filename=\"odd.png\"\r\n" +
		"Content-Type: image/png\r\n\r\n\x89PNG\r\n\x1a\n" +
		"trailing-quote=\"\r\nembedded=\"quote\r\n--BOUND--\r\n")
	req := httptest.NewRequest("POST", "/v1/images/edits", bytes.NewReader(body))
	req.Header.Set("Content-Type", "Multipart/Form-Data; boundary=BOUND")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req

	got, err := readRequestBodyWithDiagnostics(c)
	if err != nil {
		t.Fatalf("expected no error, got %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("mixed-case multipart body was rewritten: %d -> %d bytes\n got=%q\nwant=%q", len(body), len(got), got, body)
	}
}

func TestRequestHasJSONContentType(t *testing.T) {
	mk := func(ct string) *http.Request {
		req := httptest.NewRequest("POST", "/", nil)
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		return req
	}
	cases := map[string]bool{
		"multipart/form-data; boundary=x":   false,
		"application/json":                  true,
		"application/json; charset=utf-8":   true,
		"application/vnd.api+json":          true,
		"":                                  true, // 旧行为：缺头按 JSON 处理
		"text/plain":                        false,
		"application/x-www-form-urlencoded": false,
		"application/octet-stream":          false,
		"garbage":                           false,
		// 边界：multipart 与 JSON 判定的大小写、参数、后缀、空白处理。
		"MULTIPART/FORM-DATA; boundary=x": false, // 媒体类型大小写不敏感
		"multipart/form-data":             false, // 无 boundary 参数仍是 multipart
		"multipart/mixed; boundary=x":     false, // 其他 multipart 子类型也不是 JSON
		"application/json;charset=utf-8":  true,  // 参数前无空格
		"Application/JSON; Charset=UTF-8": true,  // 媒体类型与参数名大小写不敏感
		"application/problem+json":        true,  // +json 结构化后缀
		"application/json-patch+json":     true,  // 复合 +json 后缀
		" application/json ":              true,  // 首尾空白
		"application/xml":                 false,
	}
	for ct, want := range cases {
		if got := requestHasJSONContentType(mk(ct)); got != want {
			t.Errorf("ct=%q got=%v want=%v", ct, got, want)
		}
	}
}
