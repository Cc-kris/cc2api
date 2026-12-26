//go:build integration

package repository

import "testing"

func TestV09VerificationHarnessEnvironment(t *testing.T) {
	const dsn = "postgres://v09@127.0.0.1:15432/postgres?sslmode=disable"
	for _, tc := range []struct {
		name, network, dsn, redis, fixture string
		valid                              bool
	}{
		{name: "none", network: "none", valid: true},
		{name: "loopback", network: "loopback", valid: true},
		{name: "empty", network: "database", dsn: dsn, redis: "127.0.0.1:16379", fixture: "empty", valid: true},
		{name: "sanitized", network: "database", dsn: dsn, redis: "127.0.0.1:16379", fixture: "sanitized", valid: true},
		{name: "invalid policy", network: "public"},
		{name: "ambient database", network: "none", dsn: dsn},
		{name: "ambient redis", network: "loopback", redis: "127.0.0.1:16379"},
		{name: "missing fixture", network: "database", dsn: dsn, redis: "127.0.0.1:16379"},
		{name: "remote database", network: "database", dsn: "postgres://v09@192.0.2.1:15432/postgres?sslmode=disable", redis: "127.0.0.1:16379", fixture: "empty"},
		{name: "remote redis", network: "database", dsn: dsn, redis: "192.0.2.1:16379", fixture: "empty"},
		{name: "shared user", network: "database", dsn: "postgres://postgres@127.0.0.1:15432/postgres?sslmode=disable", redis: "127.0.0.1:16379", fixture: "empty"},
		{name: "extra options", network: "database", dsn: dsn + "&host=192.0.2.1", redis: "127.0.0.1:16379", fixture: "empty"},
		{name: "same ports", network: "database", dsn: dsn, redis: "127.0.0.1:15432", fixture: "empty"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validateV09IntegrationEnvironment(tc.network, tc.dsn, tc.redis, tc.fixture)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, got error=%v", tc.valid, err)
			}
		})
	}
}
