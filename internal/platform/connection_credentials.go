package platform

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"

	"github.com/jackc/pgx/v5"
)

type connectionCredentials struct {
	aead cipher.AEAD
}

func newConnectionCredentials(key []byte) (connectionCredentials, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return connectionCredentials{}, err
	}
	aead, err := cipher.NewGCM(block)
	return connectionCredentials{aead: aead}, err
}

func (c connectionCredentials) put(ctx context.Context, tx pgx.Tx, tenant, source, password string) error {
	nonce := make([]byte, c.aead.NonceSize())
	rand.Read(nonce)
	aad := []byte(tenant + "/" + source)
	sealed := c.aead.Seal(nonce, nonce, []byte(password), aad)
	_, err := tx.Exec(ctx, `
		INSERT INTO rulehub_connection_credentials (tenant_id, source_id, sealed_password)
		VALUES ($1,$2,$3)
		ON CONFLICT (tenant_id, source_id) DO UPDATE SET sealed_password=EXCLUDED.sealed_password
	`, tenant, source, sealed)
	return err
}

func (c connectionCredentials) get(ctx context.Context, tx pgx.Tx, tenant, source string) (string, error) {
	var sealed []byte
	err := tx.QueryRow(ctx, "SELECT sealed_password FROM rulehub_connection_credentials WHERE tenant_id=$1 AND source_id=$2", tenant, source).Scan(&sealed)
	if err != nil {
		return "", err
	}
	n := c.aead.NonceSize()
	if len(sealed) <= n {
		return "", errors.New("stored source credential is invalid")
	}
	password, err := c.aead.Open(nil, sealed[:n], sealed[n:], []byte(tenant+"/"+source))
	if err != nil {
		return "", errors.New("stored source credential is unavailable")
	}
	return string(password), nil
}
