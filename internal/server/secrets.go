package server

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"time"
)

type sqlExec interface {
	Exec(string, ...any) (sql.Result, error)
}

// secretKey returns the instance master key that seals secret_versions rows.
func (a *Server) secretKey() ([]byte, string, error) {
	a.secretKeyOnce.Do(func() {
		path := filepath.Join(a.data, "secrets.key")
		key, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			key = make([]byte, 32)
			if _, err = rand.Read(key); err == nil {
				err = os.WriteFile(path, key, 0600)
			}
		}
		if err == nil && len(key) != 32 {
			err = errors.New("invalid secrets key")
		}
		sum := sha256.Sum256(key)
		a.secretKeyValue, a.secretKeyID, a.secretKeyErr = key, hex.EncodeToString(sum[:8]), err
	})
	return a.secretKeyValue, a.secretKeyID, a.secretKeyErr
}

func secretAAD(id, purpose string, workspace any) []byte {
	ws, _ := workspace.(string)
	return []byte(id + "\x00" + purpose + "\x00" + ws)
}

func (a *Server) sealSecret(db sqlExec, workspace any, purpose, plaintext string) (string, error) {
	key, keyID, err := a.secretKey()
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	id, nonce := randomID(), make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nil, nonce, []byte(plaintext), secretAAD(id, purpose, workspace))
	_, err = db.Exec("INSERT INTO secret_versions(id,workspace_id,purpose,key_id,nonce,ciphertext,created_at) VALUES(?,?,?,?,?,?,?)", id, workspace, purpose, keyID, nonce, sealed, time.Now().Unix())
	return id, err
}

func (a *Server) openSecret(id string) (string, error) {
	return a.readSecret(a.store.DB, id)
}

func (a *Server) readSecret(q interface{ QueryRow(string, ...any) *sql.Row }, id string) (string, error) {
	var purpose, keyID string
	var workspace sql.NullString
	var nonce, sealed []byte
	var revoked sql.NullInt64
	if err := q.QueryRow("SELECT workspace_id,purpose,key_id,nonce,ciphertext,revoked_at FROM secret_versions WHERE id=?", id).Scan(&workspace, &purpose, &keyID, &nonce, &sealed, &revoked); err != nil {
		return "", errors.New("secret unavailable")
	}
	key, currentID, err := a.secretKey()
	if err != nil {
		return "", err
	}
	if revoked.Valid || keyID != currentID {
		return "", errors.New("secret unavailable")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	var ws any
	if workspace.Valid {
		ws = workspace.String
	}
	plain, err := gcm.Open(nil, nonce, sealed, secretAAD(id, purpose, ws))
	if err != nil {
		return "", errors.New("secret unavailable")
	}
	return string(plain), nil
}
