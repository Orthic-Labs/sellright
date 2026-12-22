package account

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/auth"
	"github.com/Orthic-Labs/sellright/engine/internal/httpx"
	"golang.org/x/crypto/bcrypt"
)

// A full password queue answers 503 BUSY with Retry-After, which is not a wrong password.
func TestFullPasswordQueueIsBusy(t *testing.T) {
	slow, err := bcrypt.GenerateFromPassword([]byte("x"), 12)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{Deps: Deps{Gate: auth.NewPasswordGate()}}
	ctx, cancel := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	for range 68 { // four at work and sixty-four waiting
		wg.Go(func() { _, _ = s.Gate.Verify(ctx, "x", string(slow)) })
	}
	gone, stop := context.WithCancel(t.Context())
	stop()                                          // a probe that does not stay in the queue
	password := "$2b$04$" + strings.Repeat("a", 53) // costs a probe that does get a place next to nothing
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		_, err := s.verifyPassword(gone, "x", &password)
		var busy *httpx.Error
		if errors.As(err, &busy) {
			if busy.Status != 503 || busy.Code != "BUSY" || busy.RetryAfter != 2*time.Second {
				t.Fatalf("%+v", busy)
			}
			return
		}
	}
	t.Fatal("the queue was never full")
}
