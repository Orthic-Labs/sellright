package checkoutrules

// Read-only tables copied from packages/api/src/checkout/address-rules.ts; the corpus test covers every entry.

var noPostcode = map[string]bool{
	"AE": true, "AG": true, "AN": true, "AO": true, "AW": true, "BF": true, "BI": true, "BJ": true, "BO": true, "BS": true, "BW": true, "BZ": true, "CD": true, "CF": true, "CG": true, "CI": true,
	"CK": true, "CM": true, "DJ": true, "DM": true, "ER": true, "FJ": true, "GA": true, "GD": true, "GH": true, "GM": true, "GQ": true, "GY": true, "HK": true, "IE": true, "JM": true, "KE": true,
	"KI": true, "KM": true, "KN": true, "KP": true, "LC": true, "ML": true, "MO": true, "MR": true, "MW": true, "NR": true, "NU": true, "QA": true, "RW": true, "SB": true, "SC": true, "SL": true,
	"SO": true, "SR": true, "ST": true, "SY": true, "TD": true, "TF": true, "TG": true, "TK": true, "TL": true, "TO": true, "TT": true, "TV": true, "UG": true, "VU": true, "YE": true, "ZW": true,
}

type regionList struct {
	name, example string
	regions       map[string]string
}

// has compares a folded value with every code and folded name.
func (l regionList) has(folded string) bool {
	if l.name == "US state" && folded == "WASHINGTONDC" {
		return true
	}
	for code, name := range l.regions {
		if folded == code || folded == foldRegion(name) {
			return true
		}
	}
	return false
}

var regionLists = map[string]regionList{
	"US": {"US state", `"CA" or "California"`, map[string]string{
		"AL": "Alabama", "AK": "Alaska", "AZ": "Arizona", "AR": "Arkansas", "CA": "California",
		"CO": "Colorado", "CT": "Connecticut", "DE": "Delaware", "DC": "District of Columbia", "FL": "Florida",
		"GA": "Georgia", "HI": "Hawaii", "ID": "Idaho", "IL": "Illinois", "IN": "Indiana",
		"IA": "Iowa", "KS": "Kansas", "KY": "Kentucky", "LA": "Louisiana", "ME": "Maine",
		"MD": "Maryland", "MA": "Massachusetts", "MI": "Michigan", "MN": "Minnesota", "MS": "Mississippi",
		"MO": "Missouri", "MT": "Montana", "NE": "Nebraska", "NV": "Nevada", "NH": "New Hampshire",
		"NJ": "New Jersey", "NM": "New Mexico", "NY": "New York", "NC": "North Carolina", "ND": "North Dakota",
		"OH": "Ohio", "OK": "Oklahoma", "OR": "Oregon", "PA": "Pennsylvania", "RI": "Rhode Island",
		"SC": "South Carolina", "SD": "South Dakota", "TN": "Tennessee", "TX": "Texas", "UT": "Utah",
		"VT": "Vermont", "VA": "Virginia", "WA": "Washington", "WV": "West Virginia", "WI": "Wisconsin",
		"WY": "Wyoming", "AS": "American Samoa", "GU": "Guam", "MP": "Northern Mariana Islands", "PR": "Puerto Rico",
		"VI": "US Virgin Islands", "UM": "US Minor Outlying Islands", "AA": "Armed Forces Americas", "AE": "Armed Forces Europe", "AP": "Armed Forces Pacific",
	}},
	"CA": {"Canadian province", `"ON" or "Ontario"`, map[string]string{
		"AB": "Alberta", "BC": "British Columbia", "MB": "Manitoba", "NB": "New Brunswick", "NL": "Newfoundland and Labrador",
		"NS": "Nova Scotia", "NT": "Northwest Territories", "NU": "Nunavut", "ON": "Ontario", "PE": "Prince Edward Island",
		"QC": "Québec", "SK": "Saskatchewan", "YT": "Yukon",
	}},
	"AU": {"Australian state", `"NSW" or "New South Wales"`, map[string]string{
		"ACT": "Australian Capital Territory", "NSW": "New South Wales", "NT": "Northern Territory", "QLD": "Queensland", "SA": "South Australia",
		"TAS": "Tasmania", "VIC": "Victoria", "WA": "Western Australia",
	}},
}
