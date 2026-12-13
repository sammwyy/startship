package server

import (
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/sammwyy/startship/internal/config"
	"github.com/sammwyy/startship/internal/store"
)

type Record = store.Record
type Store = store.Store

var errInvalid = errors.New("invalid request")

func randomID() string { return store.RandomID() }

// databaseWait bounds how long startup waits for PostgreSQL to accept connections.
const databaseWait = 2 * time.Minute

// openDatabase connects to the configured PostgreSQL database, waiting for a
// database container that is still starting, and keeps the connection
// settings out of the environment inherited by builds and deployments.
func openDatabase(settings config.Daemon) (*Store, error) {
	os.Unsetenv("STARTSHIP_DATABASE_URL")
	os.Unsetenv("STARTSHIP_DATABASE_PASSWORD_FILE")
	if settings.DatabaseURL == "" {
		return nil, errors.New("database_url is not set; point it at the PostgreSQL database (STARTSHIP_DATABASE_URL)")
	}
	deadline := time.Now().Add(databaseWait)
	for attempt := 1; ; attempt++ {
		s, err := store.Open(settings.DatabaseURL, settings.DatabasePasswordFile)
		if err == nil {
			return s, nil
		}
		if time.Now().After(deadline) || !store.IsConnectionError(err) {
			return nil, fmt.Errorf("open database: %w", err)
		}
		if attempt == 1 {
			log.Printf("waiting for PostgreSQL: %v", err)
		}
		time.Sleep(2 * time.Second)
	}
}
