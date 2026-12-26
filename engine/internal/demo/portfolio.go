package demo

import (
	"context"
	"strconv"

	"github.com/Orthic-Labs/sellright/engine/internal/tenancy"
)

const demoHost = "demo.sellright.cc"

// sampleName is what a visitor's store is called at first.
func sampleName(site string) string {
	if kindOf(site) == portfolioSite {
		return "Northlight Studio"
	}
	return "Everyday Supply"
}

type seedGallery struct {
	name, slug, parent, description string
	pictures                        int
}

// seedGalleries are in the order visitors see them. generate-demo-assets.mjs draws portfolio-<slug>-<n>.webp for each, and
// every third picture upright; keep the two lists together.
var seedGalleries = []seedGallery{
	{"First Light", "first-light", "", "Ridges before the day begins.", 6},
	{"Dunes", "dunes", "", "Sand, wind and long shadows.", 6},
	{"Open Water", "open-water", "", "A horizon and not much else.", 6},
	{"Nightfall", "nightfall", "", "The same hills, hours later.", 6},
	{"Field Notes", "field-notes", "", "One walk, one gallery.", 0},
	{"03.05.2026", "field-notes-2026-05-03", "field-notes", "", 3},
	{"12.04.2026", "field-notes-2026-04-12", "field-notes", "", 3},
}

// seedPrints are what the portfolio sells once its visitor lets it: pictures of its own galleries.
var seedPrints = []seedProduct{
	{"First Light, print", "first-light-print", "PRINT-FIRST-LIGHT", 6500, "prints", "Ridges before the day begins, on heavy matte paper.", [2]string{"30 x 20 cm", "60 x 40 cm"}},
	{"Dunes, print", "dunes-print", "PRINT-DUNES", 6500, "prints", "Sand, wind and long shadows, on heavy matte paper.", [2]string{"30 x 20 cm", "60 x 40 cm"}},
	{"Nightfall, print", "nightfall-print", "PRINT-NIGHTFALL", 7500, "prints", "The same hills, hours later, on heavy matte paper.", [2]string{"30 x 20 cm", "60 x 40 cm"}},
}

func (g seedGallery) picture(n int) string {
	return "demo-seed/portfolio-" + g.slug + "-" + strconv.Itoa(n) + ".webp"
}

// seedPortfolio fills a new visitor's store with galleries of drawn pictures.
func seedPortfolio(ctx context.Context, tx *tenancy.Tx, store string) error {
	for at, g := range seedGalleries {
		if _, err := tx.Exec(ctx, `INSERT INTO collection(store_id,slug,name,description,parent_id,position)
			VALUES($1,$2,$3,nullif($4,''),(SELECT id FROM collection WHERE store_id=$1 AND slug=$5),$6)`, store, g.slug, g.name, g.description, g.parent, at); err != nil {
			return err
		}
		for n := 1; n <= g.pictures; n++ {
			width, height := 1800, 1200
			if n%3 == 0 {
				width, height = height, width
			}
			if _, err := tx.Exec(ctx, `WITH a AS (INSERT INTO asset(store_id,type,path,width,height,alt) VALUES($1,'image',$3,$4,$5,$6) RETURNING id)
				INSERT INTO collection_asset(store_id,collection_id,asset_id,position) SELECT $1,c.id,a.id,$7 FROM a, collection c WHERE c.store_id=$1 AND c.slug=$2`,
				store, g.slug, g.picture(n), width, height, "Drawn landscape, "+g.name+" "+strconv.Itoa(n), n-1); err != nil {
				return err
			}
		}
	}
	return nil
}
