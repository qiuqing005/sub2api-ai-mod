// Command release-migrate applies this release's embedded migrations with a
// short lock wait; it neither starts HTTP listeners nor runs background jobs.
package main

import (
	"context"
	"database/sql"
	"log"
	"net"
	"net/url"
	"os"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/repository"
	_ "github.com/lib/pq"
)

func main() {
	host, name := os.Getenv("DATABASE_HOST"), os.Getenv("DATABASE_DBNAME")
	user, password := os.Getenv("DATABASE_USER"), os.Getenv("DATABASE_PASSWORD")
	if host == "" || name == "" || user == "" || password == "" {
		log.Fatal("missing migration database settings")
	}
	target := url.URL{Scheme: "postgres", Host: net.JoinHostPort(host, "5432"), Path: "/" + name, User: url.UserPassword(user, password)}
	query := url.Values{"sslmode": {"disable"}, "connect_timeout": {"4"}, "lock_timeout": {"2000"},
		"statement_timeout": {"480000"}, "application_name": {"sub2api-release-migrate"}}
	target.RawQuery = query.Encode()
	db, err := sql.Open("postgres", target.String())
	if err != nil {
		log.Fatal("invalid migration database configuration")
	}
	defer db.Close()
	db.SetMaxOpenConns(3)
	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Minute)
	defer cancel()
	if err := repository.ApplyMigrations(ctx, db); err != nil {
		log.Fatal(err)
	}
	log.Print("embedded migrations applied")
}
