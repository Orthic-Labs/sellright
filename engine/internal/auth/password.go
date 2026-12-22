package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
	"golang.org/x/crypto/scrypt"

	"github.com/Orthic-Labs/sellright/engine/internal/jsnum"
)

// The stored format is a PHC Argon2id string with the OWASP baseline cost.
const (
	argonMemoryKiB = 19_456
	argonPasses    = 2
	argonThreads   = 1
	argonTagLen    = 32
	argonSaltLen   = 16
)

// AdminPasswordMin is the one minimum length for every admin password a person chooses.
const AdminPasswordMin = 10

// HashPassword returns the hash to store.
func HashPassword(password string) string {
	salt := make([]byte, argonSaltLen)
	_, _ = rand.Read(salt)
	tag := argon2.IDKey([]byte(password), salt, argonPasses, argonMemoryKiB, argonThreads, argonTagLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version, argonMemoryKiB, argonPasses, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(tag))
}

type argonHash struct {
	memory, passes, threads int64
	salt, tag               []byte
}

var argonShape = regexp.MustCompile(`^\$argon2id\$v=(\d+)\$m=(\d+),t=(\d+),p=(\d+)\$([A-Za-z0-9+/]+)\$([A-Za-z0-9+/]+)$`)

// parseArgon caps every cost: a malformed row must not be able to ask for unbounded memory or time at sign-in.
func parseArgon(stored string) *argonHash {
	m := argonShape.FindStringSubmatch(stored)
	if m == nil {
		return nil
	}
	var n [4]int64
	for i := range n {
		v, ok := jsnum.Number(m[i+1])
		whole, safe := jsnum.SafeInteger(v)
		if !ok || !safe {
			return nil
		}
		n[i] = whole
	}
	h := &argonHash{memory: n[1], passes: n[2], threads: n[3]}
	var err1, err2 error
	h.salt, err1 = base64.RawStdEncoding.Strict().DecodeString(m[5])
	h.tag, err2 = base64.RawStdEncoding.Strict().DecodeString(m[6])
	if n[0] != argon2.Version || h.threads < 1 || h.threads > 8 || h.memory < 8*h.threads || h.memory > 65_536 ||
		h.passes < 1 || h.passes > 10 || err1 != nil || len(h.salt) < 8 || len(h.salt) > 64 ||
		err2 != nil || len(h.tag) < 16 || len(h.tag) > 64 {
		return nil
	}
	return h
}

// The 22nd salt character carries only two bits. bcrypt here compares the salt text as stored, but the TypeScript
// library re-encodes it and so never accepts another spelling.
var bcryptShape = regexp.MustCompile(`^\$2[aby]\$(0[4-9]|1[0-4])\$[./A-Za-z0-9]{53}$`)

func isBcrypt(stored string) bool { return bcryptShape.MatchString(stored) }

// VerifyPassword checks a password against any stored format: Argon2id, the earlier scrypt form, and imported bcrypt. An
// empty or malformed hash matches nothing.
func VerifyPassword(password, stored string) bool {
	if isBcrypt(stored) {
		return strings.IndexByte(".Oeu", stored[28]) >= 0 && bcrypt.CompareHashAndPassword([]byte(stored), []byte(password)) == nil
	}
	if h := parseArgon(stored); h != nil {
		got := argon2.IDKey([]byte(password), h.salt, uint32(h.passes), uint32(h.memory), uint8(h.threads), uint32(len(h.tag)))
		return subtle.ConstantTimeCompare(got, h.tag) == 1
	}
	return strings.HasPrefix(stored, "scrypt$") && verifyScrypt(password, stored)
}

var hexDigits = regexp.MustCompile(`^[0-9a-fA-F]+$`)

func verifyScrypt(password, stored string) bool {
	parts := strings.Split(stored, "$")
	if len(parts) < 3 || !hexDigits.MatchString(parts[1]) || !hexDigits.MatchString(parts[2]) {
		return false
	}
	// An odd last digit is dropped, as Buffer.from(s, "hex") does.
	salt, _ := hex.DecodeString(parts[1][:len(parts[1])&^1])
	want, _ := hex.DecodeString(parts[2][:len(parts[2])&^1])
	if len(salt) == 0 || len(want) != 64 {
		return false
	}
	got, err := scrypt.Key([]byte(password), salt, 16384, 8, 1, 64) // Node's defaults
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

// PasswordNeedsRehash reports a verified hash that a successful sign-in should replace.
func PasswordNeedsRehash(stored string) bool {
	h := parseArgon(stored)
	if h == nil {
		return strings.HasPrefix(stored, "scrypt$") || isBcrypt(stored)
	}
	return h.memory != argonMemoryKiB || h.passes != argonPasses || h.threads != argonThreads || len(h.tag) != argonTagLen
}

const (
	verifyMaxConcurrent = 4
	verifyMaxQueued     = 64
)

// ErrVerifyBusy means no verification ran because too many were waiting. It is never a wrong password: a caller must not
// count it as a failed sign-in.
var ErrVerifyBusy = errors.New("password verification is saturated")

// PasswordGate bounds verifications in this process. Each costs 19 MiB and tens of milliseconds, so a flood of guesses
// would otherwise starve every other request. Use one per process.
type PasswordGate struct {
	mu      sync.Mutex
	active  int
	waiters []chan struct{}
	dummy   func() string
}

func NewPasswordGate() *PasswordGate {
	return &PasswordGate{dummy: sync.OnceValue(func() string { return HashPassword(randomHex(16)) })}
}

// Verify is VerifyPassword behind the gate. It returns ErrVerifyBusy when the queue is full, and the context's error when
// the caller gave up waiting.
func (g *PasswordGate) Verify(ctx context.Context, password, stored string) (bool, error) {
	if stored == "" {
		return false, nil
	}
	if err := g.enter(ctx); err != nil {
		return false, err
	}
	defer g.leave()
	return VerifyPassword(password, stored), nil
}

// VerifyDummy spends the time of a real verification for an account that does not exist, so timing does not reveal which
// addresses do. It waits at the same gate as Verify and fails the same way: a saturated server must not answer "busy" for
// the addresses that exist and something else for those that do not.
func (g *PasswordGate) VerifyDummy(ctx context.Context, password string) error {
	_, err := g.Verify(ctx, password, g.dummy())
	return err
}

func (g *PasswordGate) enter(ctx context.Context) error {
	g.mu.Lock()
	if g.active < verifyMaxConcurrent {
		g.active++
		g.mu.Unlock()
		return nil
	}
	if len(g.waiters) >= verifyMaxQueued {
		g.mu.Unlock()
		return ErrVerifyBusy
	}
	slot := make(chan struct{})
	g.waiters = append(g.waiters, slot)
	g.mu.Unlock()
	select {
	case <-slot:
		return nil
	case <-ctx.Done():
	}
	g.mu.Lock()
	for i, w := range g.waiters {
		if w == slot {
			g.waiters = append(g.waiters[:i], g.waiters[i+1:]...)
			g.mu.Unlock()
			return ctx.Err()
		}
	}
	g.mu.Unlock()
	g.leave() // the slot was handed over at the same moment
	return ctx.Err()
}

func (g *PasswordGate) leave() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.waiters) == 0 {
		g.active--
		return
	}
	close(g.waiters[0]) // hand the slot over; active is unchanged
	g.waiters = g.waiters[1:]
}
