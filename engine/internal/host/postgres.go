package host

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	pgMajor  = "17"
	pgBin    = "/usr/lib/postgresql/" + pgMajor + "/bin/"
	database = "sellright"
	pgKey    = "/usr/share/keyrings/sellright-postgresql.asc"
	pgSource = "/etc/apt/sources.list.d/sellright-postgresql.sources"
)

// signingKey is the PostgreSQL project's package key, B97B0AFCAA1A47F044F244A07FCC7D46ACCC4CF8, from
// https://www.postgresql.org/media/keys/ACCC4CF8.asc.
//
//go:embed pgdg.asc
var signingKey []byte

// installPostgres adds the PostgreSQL project's package source for this system and installs the server.
func (h *Host) installPostgres(codename string) error {
	if exists(pgBin + "postgres") {
		return nil
	}
	h.say("Installing PostgreSQL %s...", pgMajor)
	apt := func(args ...string) error {
		return h.run(step{name: "apt-get", args: append([]string{"-qq", "-o", "DPkg::Lock::Timeout=300"}, args...), env: []string{"DEBIAN_FRONTEND=noninteractive"}})
	}
	if err := errors.Join(apt("update"), apt("install", "-y", "--no-install-recommends", "ca-certificates")); err != nil {
		return err
	}
	if err := write(pgKey, signingKey, 0o644, ""); err != nil {
		return err
	}
	source := "Types: deb\nURIs: https://apt.postgresql.org/pub/repos/apt\nSuites: " + codename + "-pgdg\nComponents: main\nSigned-By: " + pgKey + "\n"
	if err := write(pgSource, []byte(source), 0o644, ""); err != nil {
		return err
	}
	return errors.Join(apt("update"), apt("install", "-y", "--no-install-recommends", "postgresql-"+pgMajor))
}

// cluster returns the port of this machine's PostgreSQL 17 server, and starts the server when it is down.
func (h *Host) cluster() (port string, err error) {
	out, err := h.ask(step{name: "pg_lsclusters", args: []string{"-h"}})
	if err != nil {
		return "", err
	}
	port, name, online, found := parseClusters(out)
	if !found {
		return "", errors.New("PostgreSQL " + pgMajor + " is installed, but it has no database cluster (see: pg_lsclusters)")
	}
	if online {
		return port, nil
	}
	return port, h.systemctl("enable", "--now", "postgresql@"+pgMajor+"-"+name)
}

// parseClusters picks the cluster `main` of our version, or else the first of that version.
func parseClusters(out string) (port, name string, online, found bool) {
	for line := range strings.SplitSeq(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[0] != pgMajor || found && f[1] != "main" {
			continue
		}
		port, name, online, found = f[2], f[1], strings.HasPrefix(f[3], "online"), true
	}
	return port, name, online, found
}

// sql runs a script as the server's administrator over the local socket and returns its rows. The script goes in through
// stdin: a password never shows in the process list.
func (h *Host) sql(port, db, script string) (string, error) {
	return h.ask(step{name: pgBin + "psql", args: []string{"-X", "-q", "-At", "-v", "ON_ERROR_STOP=1", "-p", port, "-d", db}, as: "postgres", env: []string{"HOME=/"},
		stdin: strings.NewReader("SET log_statement = 'none'; SET log_min_error_statement = 'panic'; SET log_min_duration_statement = -1; SET client_min_messages = 'warning';\n" + script)})
}

func (h *Host) databaseExists(port, name string) (bool, error) {
	out, err := h.sql(port, "postgres", "SELECT count(*) FROM pg_database WHERE datname = '"+name+"';")
	return out == "1", err
}

// roles makes the three accounts, or gives them these passwords again. The owner migrates; the service runs as
// sellright_app, which row-level security binds; the resolver owns two functions and cannot log in. The passwords are
// ours: hexadecimal.
func (h *Host) roles(port, owner, app string) error {
	_, err := h.sql(port, "postgres", fmt.Sprintf(`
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
`, owner, app))
	return err
}

// createDatabase makes an empty database for the owner. name is one of ours.
func (h *Host) createDatabase(port, name string) error {
	if _, err := h.sql(port, "postgres", "CREATE DATABASE "+name+" OWNER sellright TEMPLATE template0 ENCODING 'UTF8' LOCALE 'C.UTF-8';"); err != nil {
		return err
	}
	return h.connectRights(port, name)
}

// connectRights lets only our own accounts in.
func (h *Host) connectRights(port, name string) error {
	_, err := h.sql(port, "postgres", "REVOKE ALL ON DATABASE "+name+" FROM PUBLIC; GRANT CONNECT ON DATABASE "+name+" TO sellright_app;")
	return err
}

// runtimeRights gives the service what it needs on everything the owner will create.
func (h *Host) runtimeRights(port, name string) error {
	_, err := h.sql(port, name, `
GRANT USAGE ON SCHEMA public TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT SELECT, INSERT, UPDATE, DELETE ON TABLES TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT USAGE, SELECT ON SEQUENCES TO sellright_app;
ALTER DEFAULT PRIVILEGES FOR ROLE sellright IN SCHEMA public GRANT EXECUTE ON FUNCTIONS TO sellright_app;
`)
	return err
}

// dump writes the live database into a new file. The server's administrator reads it: row-level security binds the owner.
func (h *Host) dump(port, path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = h.run(step{name: "nice", args: []string{"-n", "10", pgBin + "pg_dump", "-Fc", "-p", port, "-d", database}, as: "postgres", env: []string{"HOME=/"}, stdout: f})
	return errors.Join(err, f.Sync(), f.Close())
}

// load fills an empty database from a dump, owners and rights included.
func (h *Host) load(port, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	tool := step{name: pgBin + "pg_restore", as: "postgres", env: []string{"HOME=/"}, stdin: f, args: []string{"--list"}, stdout: io.Discard}
	if err := h.run(tool); err != nil {
		return fmt.Errorf("the dump cannot be read: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	tool.args = []string{"-p", port, "-d", name, "--exit-on-error", "--single-transaction"}
	return h.run(tool)
}

// swapDatabase puts next in the live database's place and keeps the live one as previous.
func (h *Host) swapDatabase(port, next, previous string) error {
	_, err := h.sql(port, "postgres", fmt.Sprintf(`
ALTER DATABASE %[1]s ALLOW_CONNECTIONS false;
SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname IN ('%[1]s', '%[2]s');
BEGIN;
ALTER DATABASE %[1]s RENAME TO %[3]s;
ALTER DATABASE %[2]s RENAME TO %[1]s;
COMMIT;
ALTER DATABASE %[3]s ALLOW_CONNECTIONS true;
`, database, next, previous))
	if err != nil {
		// The renames happen both or not at all. When they did not, the live database opens again.
		_, open := h.sql(port, "postgres", "ALTER DATABASE "+database+" ALLOW_CONNECTIONS true;")
		return errors.Join(err, open)
	}
	return nil
}

func (h *Host) dropDatabase(port, name string) error {
	_, err := h.sql(port, "postgres", "DROP DATABASE IF EXISTS "+name+" WITH (FORCE);")
	return err
}
