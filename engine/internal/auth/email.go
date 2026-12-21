package auth

import "github.com/Orthic-Labs/sellright/engine/internal/jsnum"

// NormalizeEmail is the form every stored admin and customer address has.
func NormalizeEmail(email string) string { return jsnum.Lower(jsnum.Trim(email)) }
