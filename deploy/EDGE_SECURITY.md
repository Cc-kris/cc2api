# Edge and HTTP Ingress Security

Sub2API supports long-lived SSE and WebSocket requests. Protect request ingress
and individual socket operations without imposing a fixed timeout on the entire
response. Healthy generations can remain open while an upstream is thinking.

## Application defaults

- `server.max_header_bytes: 65536` limits HTTP/1 request headers to 64 KiB;
  Go maps it to the corresponding HTTP/2 header-list limit.
- `server.read_header_timeout: 30` bounds slow-header attacks. It does not
  limit request processing or response streaming.
- `server.max_request_body_size: 512000000` is the absolute global safety net.
- `gateway.max_body_size: 512000000` remains available to multimodal, Gemini,
  image, and video endpoints.
- `gateway.text_max_body_size: 33554432` limits the known pure-text
  `/embeddings` and `/alpha/search` endpoints to 32 MiB.
- `gateway.request_body_read_timeout_seconds: 120` bounds each individual socket
  read while receiving a request body (`0` disables it; valid range `0–3600`).
  Each `Read` arms a fresh read deadline and clears it once bytes arrive or
  `EOF` is reached, so slow uploads that continuously make progress are not cut
  off by a whole-upload timeout and long SSE responses are unaffected. On
  HTTP/2, stream read deadlines are armed only during `Read`. On HTTP/1, read
  deadlines also bound `net/http`'s implicit drain of an unread body during
  early error responses or after the handler returns, and a timed-out read keeps
  its expired deadline so the connection closes immediately rather than
  hanging or being reused.
- Stalled body reads return `408 Request Timeout` (mapped to `DEADLINE_EXCEEDED`
  for Google/Gemini endpoints) on both HTTP/1 and h2c/HTTP/2 rather than being
  misclassified as `499` or generic `400`. Client disconnects return `499`,
  oversized bodies return `413`, and non-limit failures emit payload-free
  structured diagnostics (`component`, `error_kind`, `protocol`,
  `content_length`, `content_encoding`, `chunked`, `bytes_read`,
  `read_duration_ms`) with zero request body content and zero raw socket IP.
- H2C defaults to 50 concurrent streams per connection, a 2 MiB connection
  upload window, and a 512 KiB stream upload window.
- Invalid credential abuse is limited in process by trusted client IP (IPv6
  `/64`): 120 failures per 60 seconds followed by a 60-second block. This is a
  per-instance safety net; multi-instance enforcement still belongs at the
  load balancer, CDN, or WAF.

Do not replace these controls with a single application-wide request semaphore:
an SSE request may legitimately occupy it for many minutes. Apply connection
and unauthenticated request controls at the edge; authenticated user/API-key
concurrency and buffered request bytes remain the application's responsibility.

## Trusted client IPs

When running behind a reverse proxy or CDN, configure `server.trusted_proxies`
with only the exact CIDR/IP addresses that connect directly to Sub2API. An
explicit empty list trusts no forwarded client IPs.

Example for a proxy on the same host:

```yaml
server:
  trusted_proxies:
    - 127.0.0.1/32
    - ::1/128
```

## Nginx baseline

Define shared zones in the `http` block. Tune rates to measured legitimate
traffic; the values below are conservative starting points, not universal
capacity targets.

```nginx
limit_conn_zone $binary_remote_addr zone=sub2api_conn:20m;
limit_req_zone  $binary_remote_addr zone=sub2api_auth:20m rate=5r/s;
limit_req_zone  $binary_remote_addr zone=sub2api_api:40m rate=30r/s;
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 443 ssl http2;
    server_name api.example.com;

    client_header_timeout 10s;
    client_max_body_size 512m;
    large_client_header_buffers 4 16k;
    limit_conn sub2api_conn 40;

    location ~ ^/(auth|api/auth)/ {
        limit_req zone=sub2api_auth burst=10 nodelay;
        proxy_pass http://127.0.0.1:8080;
    }

    location ~ ^/(v1/)?(embeddings|alpha/search)$ {
        client_max_body_size 32m;
        limit_req zone=sub2api_api burst=60 nodelay;
        proxy_pass http://127.0.0.1:8080;
    }

    location / {
        limit_req zone=sub2api_api burst=60 nodelay;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_read_timeout 1800s;
        proxy_send_timeout 1800s;
        proxy_pass http://127.0.0.1:8080;
    }
}
```

If Nginx gzip is enabled in the `http` block, keep `text/event-stream` out of
`gzip_types` and do not use `gzip_types *` for Sub2API. Do not use an incoming
`$http_x_forwarded_for` value unless Nginx real-IP processing is restricted to
explicit trusted proxy CIDRs.

## DDoS boundary

Application checks reduce amplification after a connection reaches Go. They
cannot absorb volumetric attacks, TLS floods, bandwidth saturation, or a large
distributed source set. Those require upstream network capacity, CDN/WAF
filtering, provider firewall rules, and origin isolation. Avoid high-cardinality
metrics or per-request database security logs during rejection storms.
