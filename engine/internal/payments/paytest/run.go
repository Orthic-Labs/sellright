package paytest

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Counts is what a comparison covered.
type Counts struct{ Scenarios, Requests, Rows, Calls, Effects, Mismatches int }

func (c Counts) String() string {
	return fmt.Sprintf("%d scenarios, %d requests, %d rows, %d provider calls, %d provider effects compared, %d mismatches", c.Scenarios, c.Requests, c.Rows, c.Calls, c.Effects, c.Mismatches)
}

func (c *Counts) add(t *Transcript) {
	c.Requests += len(t.Steps)
	c.Calls += len(t.Calls)
	c.Effects += len(t.Effects)
	for _, rows := range t.Rows {
		c.Rows += len(rows)
	}
}

// Play runs scenario n on the arm from an empty database. When the database server had no connection left for an engine,
// which says nothing about the engine, the scenario is played again.
func (a *Arm) Play(n int, s Scenario) (t *Transcript, err error) {
	for range 10 {
		before := a.refusals()
		if t, err = a.play(n, s); a.refusals() == before {
			break
		}
		time.Sleep(10 * time.Second)
	}
	return t, err
}

// refusals counts the connections Postgres refused because its slots were taken (53300).
func (a *Arm) refusals() (n int) {
	n = a.jobRefusals
	files, _ := filepath.Glob(a.LogDir + "/*.log")
	for _, f := range files {
		b, _ := os.ReadFile(f)
		n += bytes.Count(b, []byte("53300"))
	}
	return n
}

func (a *Arm) play(n int, s Scenario) (*Transcript, error) {
	if err := a.Owner.Exec("TRUNCATE store, admin_user CASCADE"); err != nil {
		return nil, err
	}
	a.Fake.Reset(fmt.Sprint(n))
	r := &R{arm: a, N: n, Store: ID(1, n), Slug: fmt.Sprintf("shop-%d", n), Code: fmt.Sprintf("PAY-%d", n), start: time.Now()}
	s.Run(r)
	return r.finish(s.Name)
}

// Select returns the scenarios of an area ("payments", ...), or those whose name contains PAY_ONLY, with their numbers.
func Select(area string) map[int]Scenario {
	out := map[int]Scenario{}
	only := strings.Split(os.Getenv("PAY_ONLY"), "|")
	for i, s := range Scenarios() {
		if strings.HasPrefix(s.Name, area+"/") && slices.ContainsFunc(only, func(part string) bool { return strings.Contains(s.Name, part) }) {
			out[i+1] = s
		}
	}
	for i, s := range sezzleStories() {
		if strings.HasPrefix(s.Name, area+"/") && slices.ContainsFunc(only, func(part string) bool { return strings.Contains(s.Name, part) }) {
			out[firstSezzle+i] = s
		}
	}
	return out
}

// Load reads recorded transcripts.
func Load(path string) (map[string]*Transcript, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	out := map[string]*Transcript{}
	lines := bufio.NewScanner(z)
	lines.Buffer(nil, 1<<26)
	for lines.Scan() {
		var t Transcript
		if err := json.Unmarshal(lines.Bytes(), &t); err != nil {
			return nil, err
		}
		out[t.Name] = &t
	}
	return out, lines.Err()
}

// Save writes transcripts, one per line.
func Save(path string, all []*Transcript) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	z := gzip.NewWriter(f)
	for _, t := range all {
		b, err := json.Marshal(t)
		if err != nil {
			return err
		}
		if _, err := z.Write(append(b, '\n')); err != nil {
			return err
		}
	}
	if err := z.Close(); err != nil {
		return err
	}
	return f.Close()
}

// Compare plays every scenario of an area on the arms. The first arm is the TypeScript engine when it is there, and its
// transcript is what the others must equal; otherwise the recorded one is.
func Compare(t *testing.T, area, recorded string, arms []*Arm, live bool) {
	t.Helper()
	selected := Select(area)
	var golden map[string]*Transcript
	if !live {
		var err error
		if golden, err = Load(recorded); err != nil {
			t.Fatal(err)
		}
	}
	counts := map[string]*Counts{}
	var keep []*Transcript
	for _, n := range slices.Sorted(maps.Keys(selected)) {
		s := selected[n]
		t.Run(strings.ReplaceAll(s.Name, "/", ": "), func(t *testing.T) {
			if s.GoOnly {
				if _, err := goArm(arms).Play(n, s); err != nil {
					t.Error(err)
				}
				return
			}
			var want *Transcript
			if !live {
				if want = golden[s.Name]; want == nil {
					t.Fatal("this scenario was never recorded")
				}
			}
			for i, a := range arms {
				got, err := a.Play(n, s)
				if err != nil {
					t.Errorf("%s: %v", a.Name, err)
					if i == 0 && live {
						return
					}
					continue
				}
				if live && i == 0 {
					want = got
					keep = append(keep, got)
					continue
				}
				if counts[a.Name] == nil {
					counts[a.Name] = &Counts{}
				}
				c := counts[a.Name]
				c.Scenarios++
				c.add(got)
				if d := want.Diff(got); d != "" {
					c.Mismatches++
					t.Errorf("%s differs\n%s", a.Name, d)
				}
			}
		})
	}
	for name, c := range counts {
		t.Logf("%s: %s", name, c)
	}
	if live && os.Getenv("PAY_RECORD") != "" && !t.Failed() {
		if err := Save(recorded, keep); err != nil {
			t.Fatal(err)
		}
	}
}

func goArm(arms []*Arm) *Arm {
	for _, a := range arms {
		if a.Name == "go" {
			return a
		}
	}
	return nil
}
