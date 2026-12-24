// Package dbroles is the SQL that prepares a PostgreSQL server for SellRight, for the installer and the container alike. A
// superuser runs it.
package dbroles

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Database is the live database's name.
const Database = "sellright"

// Roles makes the three accounts, or gives them these passwords again. The owner migrates; the service runs as sellright_app,
// which row-level security binds; the resolver owns two functions and cannot log in.
func Roles(owner, app string) string {
	return fmt.Sprintf(`
DO $$ BEGIN
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'sellright') THEN CREATE ROLE sellright; END IF;
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'sellright_app') THEN CREATE ROLE sellright_app; END IF;
  IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'sellright_resolver') THEN CREATE ROLE sellright_resolver; END IF;
END $$;
ALTER ROLE sellright LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOBYPASSRLS PASSWORD '%s';
ALTER ROLE sellright_app LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOINHERIT NOBYPASSRLS PASSWORD '%s';
ALTER ROLE sellright_resolver NOLOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION NOINHERIT BYPASSRLS;
GRANT sellright_resolver TO sellright WITH INHERIT TRUE;
ALTER ROLE sellright_app SET statement_timeout = '30s';
ALTER ROLE sellright_app SET lock_timeout = '5s';
ALTER ROLE sellright_app SET idle_in_transaction_session_timeout = '15s';
`, owner, app)
}

// Create makes an empty database for the owner. It cannot run inside a transaction. name is one of ours.
func Create(name string) string {
	return "CREATE DATABASE " + name + " OWNER sellright TEMPLATE template0 ENCODING 'UTF8' LOCALE 'C.UTF-8';"
}

// Connect lets only our own accounts into the database.
func Connect(name string) string {
	return "REVOKE ALL ON DATABASE " + name + " FROM PUBLIC; GRANT CONNECT ON DATABASE " + name + " TO sellright_app;"
}

// Rights gives the service what it needs on everything the owner will create. It runs inside the database.
const Rights = `
GRANT USAGE ON SCHEMA public TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO sellright_app;
`

// Password takes a password out of a database address. Roles writes it into SQL, so it must be one we made: hexadecimal.
func Password(name, address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil || u.User == nil {
		return "", errors.New(name + " cannot be read")
	}
	p, _ := u.User.Password()
	if len(p) < 32 || strings.Trim(p, "0123456789abcdef") != "" {
		return "", errors.New("the password in " + name + " must be at least 32 hexadecimal characters, as the installer makes them")
	}
	return p, nil
}

// Secret is a new random secret in hexadecimal.
func Secret(bytes int) string {
	raw := make([]byte, bytes)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}
