//go:build ignore

// Run only against the disposable PostgreSQL instance owned by v09-verify.
package main

import (
	"context"
	"database/sql"
	"log"
	"os"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	_ "github.com/lib/pq"
)

func main() {
	db, err := sql.Open("postgres", os.Getenv("V09_DATABASE_DSN"))
	if err != nil {
		log.Fatal("open disposable database failed")
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	started := time.Now()
	if err := repository.ApplyMigrations(ctx, db); err != nil {
		log.Fatal(err)
	}
	log.Printf("migration run completed elapsed=%s", time.Since(started))
}
