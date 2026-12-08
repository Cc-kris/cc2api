//go:build unit

package repository

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/stretchr/testify/require"
)

func TestPasskeyRepositoryListByUserIDChecksRowsCloseError(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	cred := webauthn.Credential{ID: []byte("cred-1")}
	credJSON, err := json.Marshal(cred)
	require.NoError(t, err)

	now := time.Now().UTC()
	rows := sqlmock.NewRows([]string{
		"id", "user_id", "user_handle", "name", "credential_data",
		"last_used_at", "created_at", "updated_at",
	}).AddRow(int64(1), int64(7), []byte("0123456789abcdef"), "MacBook", credJSON, nil, now, now).
		CloseError(errors.New("close failed"))

	mock.ExpectQuery("FROM passkey_credentials").
		WithArgs(int64(7)).
		WillReturnRows(rows)

	repo := NewPasskeyRepository(db)
	_, err = repo.ListByUserID(context.Background(), 7)
	require.ErrorContains(t, err, "close failed")
	require.NoError(t, mock.ExpectationsWereMet())
}

func TestPasskeyRepositoryListByUserIDSuccess(t *testing.T) {
	db, mock, err := sqlmock.New()
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	cred := webauthn.Credential{
		ID:    []byte("cred-1"),
		Flags: webauthn.CredentialFlags{BackupEligible: true, BackupState: true},
	}
	credJSON, err := json.Marshal(cred)
	require.NoError(t, err)

	now := time.Now().UTC()
	rows := sqlmock.NewRows([]string{
		"id", "user_id", "user_handle", "name", "credential_data",
		"last_used_at", "created_at", "updated_at",
	}).AddRow(int64(1), int64(7), []byte("0123456789abcdef"), "MacBook", credJSON, nil, now, now)

	mock.ExpectQuery("FROM passkey_credentials").
		WithArgs(int64(7)).
		WillReturnRows(rows)

	repo := NewPasskeyRepository(db)
	records, err := repo.ListByUserID(context.Background(), 7)
	require.NoError(t, err)
	require.Len(t, records, 1)
	require.Equal(t, "MacBook", records[0].Name)
	require.True(t, records[0].Credential.Flags.BackupState)
	require.NoError(t, mock.ExpectationsWereMet())
}
