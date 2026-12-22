package replay

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
)

// partner is the TypeScript engine as a process on the same database (scripts/oracle/licensing-server.vec.ts). With one,
// the two engines take turns: what one wrote, the other has to read. The answers must still be those of the recording,
// which the TypeScript engine made alone.
type partner struct {
	url   string
	first int64 // 0: Go answers the first step; 1: TypeScript does
	turn  atomic.Int64
	steps atomic.Int64
}

// partnerFromEnv reads SHARED_TS, the partner's address, and SHARED_FIRST=ts.
func partnerFromEnv() *partner {
	url := os.Getenv("SHARED_TS")
	if url == "" {
		return nil
	}
	p := &partner{url: url}
	if os.Getenv("SHARED_FIRST") == "ts" {
		p.first = 1
	}
	return p
}

// takes reports whether the next step is the partner's.
func (p *partner) takes() bool { return p != nil && (p.turn.Add(1)+p.first)%2 == 0 }

func (p *partner) ask(message map[string]any, out any) error {
	b, err := json.Marshal(message)
	if err != nil {
		return err
	}
	res, err := http.Post(p.url, "application/json", bytes.NewReader(b))
	if err != nil {
		return err
	}
	defer func() { _ = res.Body.Close() }()
	if b, err = io.ReadAll(res.Body); err != nil {
		return err
	}
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("the TypeScript engine: %s", b)
	}
	return json.Unmarshal(b, out)
}

// tell passes a change of the scene to the partner, if there is one.
func (p *partner) tell(message map[string]any) error {
	if p == nil {
		return nil
	}
	var none struct{}
	return p.ask(message, &none)
}

type sideEffects struct {
	Mails       []map[string]string
	StripeCalls []map[string]any
	Turnstile   []map[string]string
}

func (a *App) add(e sideEffects) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.effects.Mails = append(a.effects.Mails, e.Mails...)
	a.effects.Stripe = append(a.effects.Stripe, e.StripeCalls...)
	a.effects.Turnstile = append(a.effects.Turnstile, e.Turnstile...)
}

// serve has the partner answer a step. alone is false for one of several at once; their side effects are read together.
func (p *partner) serve(a *App, s step, id string, alone bool) (*httptest.ResponseRecorder, error) {
	a.mu.Lock()
	sent := a.sent
	a.mu.Unlock()
	one := map[string]any{"method": s.Method, "path": s.Path, "headers": s.Headers, "peer": s.Peer, "stripe": s.Stripe}
	if s.Body != nil {
		one["body"] = *s.Body
	}
	var out struct {
		sideEffects
		Status, Sent int
		Text         string
		Out          map[string]string
	}
	if err := p.ask(map[string]any{"op": "http", "id": id, "step": one, "sent": sent, "alone": alone}, &out); err != nil {
		return nil, err
	}
	p.steps.Add(1)
	if alone {
		a.mu.Lock()
		a.sent = out.Sent
		a.mu.Unlock()
		a.add(out.sideEffects)
	}
	w := httptest.NewRecorder()
	for k, v := range out.Out {
		w.Header().Set(k, v)
	}
	w.WriteHeader(out.Status)
	_, _ = io.WriteString(w, out.Text)
	return w, nil
}
