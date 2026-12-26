package demo

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Orthic-Labs/sellright/engine/internal/gateway"
	"github.com/Orthic-Labs/sellright/engine/internal/settlement"
	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const (
	maxVisitors = 60 // stores: a visitor who switches has two
	lifetime    = time.Hour
)

var (
	errCapacity = errors.New("Demo is at capacity. Please try again shortly.")
	errSample   = errors.New("Could not create sample order")
)

// The settings every new visitor store starts with. No review is ever seeded.
const (
	loyaltyDefaults = `{"enabled":true,"earnRatePerDollar":1,"pointsPerDollarOff":10,"minRedeemPoints":0,"maxRedeemPercentOfSubtotal":null,"expiryDays":null}`
	reviewDefaults  = `{"enabled":true,"allowGuests":false,"autoApprove":false,"requirePurchase":false}`
)

type seedProduct struct {
	name, slug, sku       string
	price                 int
	category, description string
	colors                [2]string
}

// generate-demo-assets.mjs draws one picture per slug; keep the two lists together.
var seedProducts = []seedProduct{
	{"Studio Notebook", "studio-notebook", "NOTEBOOK", 1800, "desk", "Lay-flat pages, a cloth cover and room for the next idea.", [2]string{"Sage", "Ink"}},
	{"Everyday Tote", "everyday-tote", "TOTE", 2400, "carry", "A generous cotton carryall with an inside pocket and comfortable handles.", [2]string{"Natural", "Ink"}},
	{"Stoneware Cup", "stoneware-cup", "CUP", 2200, "home", "A quietly sculptural cup with a soft matte glaze. Holds 300 ml.", [2]string{"Cloud", "Slate"}},
	{"Desk Tray", "desk-tray", "TRAY", 3200, "desk", "Keep keys, pens and daily essentials in one considered place.", [2]string{"Rose", "Stone"}},
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails: the runtime aborts the process instead
	return hex.EncodeToString(b)
}

func uuid() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b)
	return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// provisionStore creates one visitor's sandbox in one transaction: store, admin, session, catalogue and customers.
func (d *Demo) provisionStore(ctx context.Context, site string) (*visitor, error) {
	id, adminID := uuid(), uuid()
	v := &visitor{id: id, site: site, slug: "demo-v-" + strings.ReplaceAll(id, "-", ""), token: randomHex(32), csrf: randomHex(24), adminID: adminID,
		expiresAt: d.now().Add(lifetime).UTC().Format("2006-01-02T15:04:05.000Z")}
	v.csrfHash = sha(v.csrf)
	portfolio := site == portfolioSite
	start, kind := "https://"+demoHost+"/shop", ""
	if portfolio {
		start, kind = "https://"+demoHost+"/", `,"portfolio":true,"selling":false,"identity":{"tagline":"Landscapes, drawn by a program for this demo."}`
	}
	config := `{"demo":true,"demoSession":1,"expiresAt":"` + v.expiresAt + `","adminId":"` + adminID + `","csrfHash":"` + v.csrfHash +
		`","storefrontUrl":"` + start + `","payments":{"stripe":false,"nmi":false,"sezzle":false,"cod":false,"manual":false},"loyalty":` +
		loyaltyDefaults + `,"reviews":` + reviewDefaults + kind + `}`
	err := d.scoped(ctx, id, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('demo-visitor-capacity',0))"); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, "SELECT count(*)::int FROM store WHERE config->>'demoSession'='1'").Scan(&n); err != nil {
			return err
		}
		if n >= maxVisitors {
			return errCapacity
		}
		exec := func(sql string, args ...any) error {
			_, err := tx.Exec(ctx, sql, args...)
			return err
		}
		insert := func(sql string, args ...any) (created string, err error) {
			err = tx.QueryRow(ctx, sql, args...).Scan(&created)
			return created, err
		}
		if err := exec("INSERT INTO store(id,slug,name,currency,config) VALUES($1,$2,$3,$4,$5::jsonb)", id, v.slug, sampleName(site), "USD", config); err != nil {
			return err
		}
		// A visitor holds the public password: is_installation_admin is written out, so no edit can admit true unseen.
		if err := exec("INSERT INTO admin_user(id,email,is_installation_admin) VALUES($1,$2,false)", adminID, v.slug+"@demo.invalid"); err != nil {
			return err
		}
		if err := exec("INSERT INTO admin_user_store(admin_user_id,store_id,role) VALUES($1,$2,'manager')", adminID, id); err != nil {
			return err
		}
		if err := exec("INSERT INTO session(admin_user_id,token_hash,expires_at) VALUES($1,$2,$3::timestamptz)", adminID, sha(v.token), v.expiresAt); err != nil {
			return err
		}
		categories := map[string]string{}
		products, pictureOf, bigger := seedProducts, func(p seedProduct) string { return "demo-seed/" + p.slug + ".webp" }, 200
		if portfolio {
			if err := seedPortfolio(ctx, tx, id); err != nil {
				return err
			}
			products, pictureOf, bigger = seedPrints, func(p seedProduct) string {
				return "demo-seed/portfolio-" + strings.TrimSuffix(p.slug, "-print") + "-1.webp"
			}, 6000
		} else {
			for _, c := range [][2]string{{"Desk & Paper", "desk"}, {"Everyday Carry", "carry"}, {"At Home", "home"}} {
				collection, err := insert("INSERT INTO collection(store_id,slug,name,description) VALUES($1,$2,$3,$4) RETURNING id::text", id, c[1], c[0], "Considered essentials for everyday rituals.")
				if err != nil {
					return err
				}
				categories[c[1]] = collection
			}
		}
		for i, p := range products {
			product, err := insert("INSERT INTO product(store_id,slug,name,status,description,product_type,tags) VALUES($1,$2,$3,'active',$4,$5,$6) RETURNING id::text",
				id, p.slug, p.name, p.description, p.category, []string{"demo", p.category})
			if err != nil {
				return err
			}
			if collection := categories[p.category]; collection != "" {
				if err := exec("INSERT INTO collection_product(store_id,collection_id,product_id,position) VALUES($1,$2,$3,$4)", id, collection, product, i); err != nil {
					return err
				}
			}
			width, height := 1000, 1250
			if portfolio {
				width, height = 1800, 1200
			}
			asset, err := insert("INSERT INTO asset(store_id,type,path,width,height,alt) VALUES($1,'image',$2,$4,$5,$3) RETURNING id::text",
				id, pictureOf(p), p.name+" — synthetic demo product photo", width, height)
			if err != nil {
				return err
			}
			if err := exec("UPDATE product SET featured_asset_id=$1 WHERE id=$2", asset, product); err != nil {
				return err
			}
			if err := exec("INSERT INTO product_asset(store_id,product_id,asset_id,position) VALUES($1,$2,$3,0)", id, product, asset); err != nil {
				return err
			}
			for n, color := range p.colors {
				code := "DEMO-" + p.sku
				if n > 0 {
					code += "-ALT"
				}
				variant, err := insert(`INSERT INTO product_variant(store_id,product_id,sku,name,price,fulfillment_type,weight_g)
          VALUES($1,$2,$3,$4,$5,'physical',200) RETURNING id::text`, id, product, code, p.name+" / "+color, p.price+n*bigger)
				if err != nil {
					return err
				}
				if err := exec("INSERT INTO stock(store_id,variant_id,on_hand) VALUES($1,$2,$3)", id, variant, 24+i*8); err != nil {
					return err
				}
				if err := exec("INSERT INTO variant_asset(store_id,variant_id,asset_id,position) VALUES($1,$2,$3,0)", id, variant, asset); err != nil {
					return err
				}
			}
		}
		if err := exec(`INSERT INTO shipping_method(store_id,code,name,calculator) VALUES($1,'standard','Standard delivery','{"flat":500}'),($1,'express','Express delivery','{"flat":1200}')`, id); err != nil {
			return err
		}
		if err := exec("INSERT INTO promotion(store_id,code,type,value,enabled) VALUES($1,'WELCOME10','percentage',10,true)", id); err != nil {
			return err
		}
		for i, name := range []string{"Alex Morgan", "Jamie Lee", "Sam Rivera"} {
			first, last, _ := strings.Cut(name, " ")
			if err := exec("INSERT INTO customer(store_id,email,first_name,last_name) VALUES($1,$2,$3,$4)", id, fmt.Sprintf("sample%d@demo.invalid", i), first, last); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return v, nil
}

// settle is the demo's synthetic payment: only this process grants it, through the engine's one settlement. It enables
// no manual payment for shoppers and adds no provider.
func (d *Demo) settle(ctx context.Context, v *visitor, code string) (state string, err error) {
	err = d.db.WithStore(ctx, v.id, func(ctx context.Context, tx *tenancy.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1,0))", "pay:"+v.id+":"+code); err != nil {
			return err
		}
		var orderID string
		var total int64
		err := tx.QueryRow(ctx, `SELECT id::text,state::text,grand_total FROM "order" WHERE store_id=$1 AND code=$2 FOR UPDATE`, v.id, code).Scan(&orderID, &state, &total)
		if tenancy.NoRows(err) {
			return errors.New("Demo order missing")
		}
		if err != nil || state != "PendingPayment" {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE "order" SET metadata=coalesce(metadata,'{}'::jsonb)||'{"syntheticDemo":true}'::jsonb WHERE id=$1`, orderID); err != nil {
			return err
		}
		ref := "demo:" + v.id + ":" + orderID
		applied, err := d.settlement.ApplyPayment(ctx, tx, settlement.PaymentApplication{OrderID: orderID, Method: "manual", Amount: &total,
			Result: gateway.PaymentResult{State: gateway.Settled, ProviderRef: &ref, Metadata: []byte(`{"syntheticDemo":true}`)}})
		state = string(applied.Order)
		return err
	})
	return state, err
}

// seedOrders places and pays three sample orders through the engine's own checkout.
func (d *Demo) seedOrders(ctx context.Context, v *visitor) error {
	for i := range 3 {
		body := newObject("items", []any{newObject("sku", "DEMO-"+seedProducts[i].sku, "quantity", float64(i+1))}, "email", fmt.Sprintf("sample%d@demo.invalid", i),
			"shippingAddress", syntheticAddress(), "shippingMethodCode", "standard")
		r := d.call(ctx, v, "/v1/shop/checkout", "POST", body, map[string]string{"idempotency-key": fmt.Sprintf("demo-seed-%d", i)})
		if !r.ok() {
			d.log.Error("demo: sample order refused", "status", r.status)
			return errSample
		}
		order, err := parseJSON(r.body.Bytes())
		if err != nil {
			return errSample
		}
		code, _ := get(order, "code").(string)
		if _, err := d.settle(ctx, v, code); err != nil {
			return err
		}
	}
	return nil
}

// provision makes a seeded sandbox, one at a time, and leaves nothing behind when it cannot.
func (d *Demo) provision(ctx context.Context, site string) (*visitor, error) {
	defer d.locks.lock("provision")()
	v, err := d.provisionStore(ctx, site)
	if err != nil {
		return nil, err
	}
	if site == portfolioSite { // nothing to order
		return v, nil
	}
	if err := d.seedOrders(ctx, v); err != nil {
		if gone := d.remove(ctx, v.id); gone != nil {
			return nil, gone
		}
		return nil, err
	}
	return v, nil
}
