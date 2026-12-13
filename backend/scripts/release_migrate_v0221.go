//go:build ignore

package main

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"net/url"
	"os"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	_ "github.com/lib/pq"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	if os.Getenv("DATABASE_HOST") != "sub2api-postgres" || os.Getenv("DATABASE_DBNAME") != "sub2api" {
		return fmt.Errorf("migration target is outside the active Sub2API allowlist")
	}
	u := url.URL{Scheme: "postgres", Host: net.JoinHostPort(os.Getenv("DATABASE_HOST"), "5432"),
		Path: "/sub2api", User: url.UserPassword(os.Getenv("DATABASE_USER"), os.Getenv("DATABASE_PASSWORD"))}
	q := u.Query()
	q.Set("sslmode", "disable")
	q.Set("connect_timeout", "5")
	q.Set("application_name", "sub2api-v0221-migration")
	q.Set("options", "-c lock_timeout=2000 -c statement_timeout=600000")
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	if err := repository.ApplyMigrations(ctx, db); err != nil {
		return err
	}
	fmt.Println("Native migrations completed with 2-second lock timeout")
	return nil
}
