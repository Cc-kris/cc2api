//go:build unit

package admin

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"strings"
	"testing"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/Wei-Shaw/sub2api/internal/service"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func bindSMTPRequest[T any](t *testing.T, body string) T {
	t.Helper()

	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	c.Request = req

	var payload T
	require.NoError(t, c.ShouldBindJSON(&payload))
	return payload
}

func TestTestSMTPRequestUseTLSOmissionFallsBackToSavedSetting(t *testing.T) {
	req := bindSMTPRequest[TestSMTPRequest](t, `{}`)

	require.Nil(t, req.SMTPUseTLS)
	require.True(t, resolveSMTPUseTLS(req.SMTPUseTLS, &service.SMTPConfig{UseTLS: true}))
}

func TestTestSMTPRequestExplicitFalseOverridesSavedUseTLS(t *testing.T) {
	req := bindSMTPRequest[TestSMTPRequest](t, `{"smtp_use_tls":false}`)

	require.NotNil(t, req.SMTPUseTLS)
	require.False(t, resolveSMTPUseTLS(req.SMTPUseTLS, &service.SMTPConfig{UseTLS: true}))
}

func TestTestSMTPRequestExplicitTrueOverridesMissingSavedUseTLS(t *testing.T) {
	req := bindSMTPRequest[TestSMTPRequest](t, `{"smtp_use_tls":true}`)

	require.NotNil(t, req.SMTPUseTLS)
	require.True(t, resolveSMTPUseTLS(req.SMTPUseTLS, nil))
}

func TestSendTestEmailRequestPreservesUseTLSOmissionSemantics(t *testing.T) {
	omitted := bindSMTPRequest[SendTestEmailRequest](t, `{"email":"admin@example.com"}`)
	explicitFalse := bindSMTPRequest[SendTestEmailRequest](t, `{"email":"admin@example.com","smtp_use_tls":false}`)
	saved := &service.SMTPConfig{UseTLS: true}

	require.True(t, resolveSMTPUseTLS(omitted.SMTPUseTLS, saved))
	require.False(t, resolveSMTPUseTLS(explicitFalse.SMTPUseTLS, saved))
}

func startFakeLocalSMTPServer(t *testing.T) (host string, port int, captured <-chan string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	msgCh := make(chan string, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()

		reader := bufio.NewReader(conn)
		writeLine := func(line string) bool {
			_, werr := io.WriteString(conn, line+"\r\n")
			return werr == nil
		}
		if !writeLine("220 localhost ESMTP test") {
			return
		}

		for {
			line, rerr := reader.ReadString('\n')
			if rerr != nil {
				return
			}
			cmd := strings.ToUpper(strings.TrimSpace(line))
			switch {
			case strings.HasPrefix(cmd, "EHLO"), strings.HasPrefix(cmd, "HELO"):
				if !writeLine("250-localhost") || !writeLine("250 AUTH PLAIN") {
					return
				}
			case strings.HasPrefix(cmd, "AUTH "):
				if !writeLine("235 Authentication succeeded") {
					return
				}
			case strings.HasPrefix(cmd, "MAIL FROM:"):
				if !writeLine("250 OK") {
					return
				}
			case strings.HasPrefix(cmd, "RCPT TO:"):
				if !writeLine("250 OK") {
					return
				}
			case cmd == "DATA":
				if !writeLine("354 Start mail input") {
					return
				}
				var dataBuf strings.Builder
				for {
					dataLine, derr := reader.ReadString('\n')
					if derr != nil {
						return
					}
					if dataLine == ".\r\n" || dataLine == ".\n" {
						break
					}
					dataBuf.WriteString(dataLine)
				}
				msgCh <- dataBuf.String()
				if !writeLine("250 Message accepted") {
					return
				}
			case cmd == "QUIT":
				_ = writeLine("221 Bye")
				return
			default:
				if !writeLine("250 OK") {
					return
				}
			}
		}
	}()

	tcpAddr := ln.Addr().(*net.TCPAddr)
	return tcpAddr.IP.String(), tcpAddr.Port, msgCh
}

func TestSendTestEmail_EscapesSiteName(t *testing.T) {
	gin.SetMode(gin.TestMode)

	tests := []struct {
		name               string
		siteName           string
		wantSubject        string
		wantBodyContains   string
		wantBodyNotContain string
	}{
		{
			name:               "escapes_script_and_ampersand_in_html_but_keeps_plain_subject",
			siteName:           `</h1><script>alert(1)</script><h1> & Co`,
			wantSubject:        `[</h1><script>alert(1)</script><h1> & Co] Test Email`,
			wantBodyContains:   `<h1>&lt;/h1&gt;&lt;script&gt;alert(1)&lt;/script&gt;&lt;h1&gt; &amp; Co</h1>`,
			wantBodyNotContain: `<script>`,
		},
		{
			name:             "normal_site_name_unchanged",
			siteName:         "Sub2API Gateway",
			wantSubject:      "[Sub2API Gateway] Test Email",
			wantBodyContains: "<h1>Sub2API Gateway</h1>",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, port, captured := startFakeLocalSMTPServer(t)

			repo := &settingHandlerRepoStub{values: map[string]string{
				service.SettingKeySiteName: tt.siteName,
			}}
			settingSvc := service.NewSettingService(repo, &config.Config{Default: config.DefaultConfig{UserConcurrency: 5}})
			emailSvc := service.NewEmailService(repo, nil)
			h := NewSettingHandler(settingSvc, emailSvc, nil, nil, nil, nil, nil)

			payload, err := json.Marshal(map[string]any{
				"email":           "admin@example.com",
				"smtp_host":       host,
				"smtp_port":       port,
				"smtp_username":   "user",
				"smtp_password":   "pass",
				"smtp_from_email": "noreply@example.com",
				"smtp_from_name":  "Mailer",
				"smtp_use_tls":    false,
			})
			require.NoError(t, err)

			rec := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(rec)
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/admin/settings/send-test-email", bytes.NewReader(payload))
			c.Request.Header.Set("Content-Type", "application/json")

			h.SendTestEmail(c)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

			rawMsg := <-captured
			parsedMsg, err := mail.ReadMessage(strings.NewReader(rawMsg))
			require.NoError(t, err)

			dec := new(mime.WordDecoder)
			decodedSubject, err := dec.DecodeHeader(parsedMsg.Header.Get("Subject"))
			require.NoError(t, err)
			require.Equal(t, tt.wantSubject, decodedSubject)

			bodyBytes, err := io.ReadAll(quotedprintable.NewReader(parsedMsg.Body))
			require.NoError(t, err)
			body := string(bodyBytes)
			require.Contains(t, body, tt.wantBodyContains, fmt.Sprintf("body=%s", body))
			if tt.wantBodyNotContain != "" {
				require.NotContains(t, body, tt.wantBodyNotContain)
			}
		})
	}
}
