package host

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/config"
)

const (
	apiAddress        = "127.0.0.1:3300"
	storefrontAddress = "127.0.0.1:4100"
	storeSlug         = "shop"
	certDir           = dataDir + "/certs"
	flagFile          = dataDir + "/state/MAINTENANCE"
)

// dataDirs are the service's own folders.
var dataDirs = []string{"assets", "downloads", "state", "catalog", "certs"}

func secret(bytes int) string {
	raw := make([]byte, bytes)
	_, _ = rand.Read(raw)
	return hex.EncodeToString(raw)
}

// site is what the owner decides at installation.
type site struct {
	domain     string // the admin and the API
	storefront string // the shop; "" installs none
	tls        bool   // false leaves HTTPS to a proxy in front
	email      string // for the certificate authority; optional
	acme       string // another certificate authority's directory
	port       string // PostgreSQL's
}

// settings writes the first settings file. It is a file for people: they add mail and payment settings to it.
func (s site) settings(appPassword string) string {
	shop, tls := s.domain, "off"
	if s.storefront != "" {
		shop = s.storefront
	}
	if s.tls {
		tls = "auto"
	}
	lines := []string{
		"# SellRight. After a change: sudo sellright restart",
		"NODE_ENV=production",
		"HOST=127.0.0.1",
		"PORT=3300",
		"JOBS_ENABLED=1",
		"DATABASE_URL=" + address("sellright_app", appPassword, s.port),
		"",
		"# The admin's domain, the shop's domains (comma-separated), and HTTPS: auto gets and renews the certificates here,",
		"# off leaves HTTPS to a proxy in front that passes requests to 127.0.0.1:3300.",
		"SELLRIGHT_DOMAIN=" + s.domain,
		"SELLRIGHT_STOREFRONT_DOMAINS=" + s.storefront,
		"SELLRIGHT_TLS=" + tls,
		"SELLRIGHT_CERT_DIR=" + certDir,
		"SELLRIGHT_ACME_EMAIL=" + s.email,
		"SELLRIGHT_ACME_DIRECTORY=" + s.acme,
		"ADMIN_PUBLIC_URL=https://" + s.domain,
		"STOREFRONT_URL=https://" + shop,
		"",
		"# The first store.",
		"BOOTSTRAP_STORE_SLUG=" + storeSlug,
		"BOOTSTRAP_STORE_NAME=\"My Store\"",
		"BOOTSTRAP_STORE_HOSTNAMES=" + shop,
		"BOOTSTRAP_STORE_URL=https://" + shop,
		"STORE_SLUG=" + storeSlug,
		"",
		"ASSET_DIR=" + dataDir + "/assets",
		"DOWNLOAD_DIR=" + dataDir + "/downloads",
		"CATALOG_DIR=" + dataDir + "/catalog",
		"MAINTENANCE_FLAG_FILE=" + flagFile,
		"",
		"# Made on this server. The master key opens the stored payment settings and the off-site backups; it is also in the",
		"# recovery kit. Do not change it.",
		"SELLRIGHT_MASTER_KEY=" + secret(32),
		"RECOVERY_KIT_ID=" + secret(8),
		"DOWNLOAD_URL_SECRET=" + secret(32),
		"COOKIE_SECRET=" + secret(32),
		"LICENSING_HMAC_SECRET=" + secret(32),
		"CONTACT_FORM_SECRET=" + secret(32),
		"",
		"# Mail: remove the # and fill in your mail provider's settings.",
		"#SMTP_ENABLED=true",
		"#SMTP_HOST=",
		"#SMTP_PORT=587",
		"#SMTP_USER=",
		"#SMTP_PASS=",
		"#SMTP_FROM=",
		"",
		"# Off-site backups: an rclone remote and folder, for example offsite:sellright. The copies are encrypted.",
		"SELLRIGHT_OFFSITE_REMOTE=",
		"",
	}
	return strings.Join(lines, "\n")
}

func (s site) storefrontSettings() string {
	return "NODE_ENV=production\nHOST=127.0.0.1\nPORT=4100\nSELLRIGHT_API_URL=http://" + apiAddress + "\nSELLRIGHT_TRUST_FORWARDED_HOST=1\n"
}

func address(role, password, port string) string {
	return "postgres://" + role + ":" + password + "@127.0.0.1:" + port + "/" + database
}

// read returns the settings of one of our files.
func read(path string) (map[string]string, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("SellRight is not installed on this machine (" + path + " is missing)")
	}
	if err != nil {
		return nil, err
	}
	return config.ParseEnvFile(string(raw)), nil
}

// replaceSetting changes the value of NAME in the text and leaves every other line alone.
func replaceSetting(text, name, value string) string {
	line := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(name) + `=.*$`)
	if !line.MatchString(text) {
		return strings.TrimRight(text, "\n") + "\n" + name + "=" + value + "\n"
	}
	return line.ReplaceAllLiteralString(text, name+"="+value)
}

// kit is the recovery kit: what opens sealed settings and off-site backups once this server is gone.
type kit struct {
	ID          string `json:"kitId"`
	GeneratedAt string `json:"generatedAt"`
	MasterKey   string `json:"masterKey"`
	Note        string `json:"note"`
}

func newKit(settings map[string]string, now time.Time) ([]byte, error) {
	k := kit{ID: settings["RECOVERY_KIT_ID"], GeneratedAt: now.UTC().Format(time.RFC3339), MasterKey: settings["SELLRIGHT_MASTER_KEY"],
		Note: "Keep this away from the server. It opens the stored payment settings and the off-site backups, and it cannot be made again."}
	if k.ID == "" || k.MasterKey == "" {
		return nil, errors.New(settingsFile + " has no RECOVERY_KIT_ID or SELLRIGHT_MASTER_KEY")
	}
	raw, err := json.MarshalIndent(k, "", "  ")
	return append(raw, '\n'), err
}

func readKit(path string) (k kit, err error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return k, err
	}
	if err := json.Unmarshal(raw, &k); err != nil {
		return k, fmt.Errorf("%s is not a recovery kit: %w", path, err)
	}
	if k.ID == "" || k.MasterKey == "" {
		return k, fmt.Errorf("%s is not a recovery kit", path)
	}
	return k, nil
}
