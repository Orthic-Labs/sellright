package gateway_test

import (
	"encoding/json"
	"testing"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/gatewaytest"
	"github.com/Orthic-Labs/sellright/engine/internal/gateway/stripe"
	"github.com/Orthic-Labs/sellright/engine/internal/secrets"
)

const testStore = "11111111-1111-4111-8111-111111111111"

func flatAccount(a gateway.Account) map[string]any {
	var m map[string]any
	_ = json.Unmarshal(a.Identity(), &m)
	m["keys"] = []string{a.SecurityKey.Reveal(), a.TokenizationKey.Reveal(), a.PublicKey.Reveal(), a.PrivateKey.Reveal()}
	return m
}

// Account parsing, method switches and modes against the TypeScript functions, over valid and broken configuration.
func TestConfigurationMatchesTypeScriptCorpus(t *testing.T) {
	rep := gatewaytest.NewReport(t)
	for _, r := range gatewaytest.Rows(t, "config.jsonl") {
		rep.Rows[r.Kind]++
		var in struct {
			Source, ID                        string
			Method                            gateway.Method
			Mode                              gateway.Mode
			Config, Patch, Existing, Identity json.RawMessage
			Account                           struct {
				AccountID, StoreID string
				Method             gateway.Method
				Mode               gateway.Mode
				NMIEnvironment     gateway.Environment
			}
			SecretKey, PublishableKey string
		}
		if r.Kind == "deadlines" {
			continue
		}
		if err := json.Unmarshal(r.In, &in); err != nil {
			t.Fatalf("%v in %s", err, r.In)
		}
		var got any
		var err error
		switch r.Kind {
		case "config.account":
			var a gateway.Account
			if in.Source == "" { // NewAccounts reads "" as unset
				_, err = gateway.ParseAccounts("")
			} else if a, err = gateway.NewAccounts(nil, secrets.Key{}, in.Source).Configured(testStore, in.Method, in.ID, in.Mode); err == nil {
				got = flatAccount(a)
			}
		case "config.method":
			set := gateway.SettingFor(in.Config, in.Method)
			setting := map[string]any{"enabled": set.Enabled}
			if set.Mode != "" {
				setting["mode"] = set.Mode
			}
			var p gateway.SettingPatch
			if json.Unmarshal(in.Patch, &p.Toggle) != nil {
				p.Toggle = nil
				if err := json.Unmarshal(in.Patch, &p); err != nil {
					t.Fatal(err)
				}
			}
			merged, merr := gateway.MergeSetting(in.Existing, p)
			if merr != nil {
				t.Fatal(merr)
			}
			got = map[string]any{"setting": setting, "enabled": gateway.Enabled(in.Config, string(in.Method)),
				"mode": gateway.ModeFromConfig(in.Config, gateway.NMI), "stripeMode": stripe.ModeFromConfig(in.Config), "merged": merged}
		case "config.environment":
			a := in.Account
			err = gateway.AssertEnvironment(gateway.Account{AccountID: a.AccountID, StoreID: a.StoreID, Method: a.Method, Mode: a.Mode,
				NMIEnvironment: a.NMIEnvironment}, in.Identity)
			got = "ok"
		case "config.selection":
			_, err = gateway.NewAccounts(nil, secrets.Key{}, "").Selected(testStore, gateway.NMI, r.In)
		case "config.stripekeys":
			c := stripe.Creds{SecretKey: gateway.Credential(in.SecretKey), PublishableKey: gateway.Credential(in.PublishableKey)}
			got = []any{c.Configured(in.Mode), c.Publishable(in.Mode)}
		default:
			t.Fatalf("unknown kind %q", r.Kind)
		}
		if r.Error != nil {
			if err == nil || err.Error() != *r.Error || gateway.NotConfigured(err) != r.NotConfigured {
				rep.Mismatch(r, gatewaytest.JSON(t, got))
			}
		} else if err != nil || !gatewaytest.SameJSON(t, gatewaytest.JSON(t, got), string(r.Out)) {
			msg := gatewaytest.JSON(t, got)
			if err != nil {
				msg += " error " + err.Error()
			}
			rep.Mismatch(r, msg)
		}
	}
	rep.Done("config.account", "config.method", "config.environment", "config.selection", "config.stripekeys")
}
