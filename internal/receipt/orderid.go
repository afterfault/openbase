// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package receipt

import (
	"bytes"
	"encoding/json"
	"html"
	"net/url"
	"regexp"
	"strings"
)

// Where an order ID was found.
const (
	OrderFromJSON     = "json"
	OrderFromLocation = "location"
	OrderFromText     = "text"
)

// orderKeys are the JSON member names, lower-cased without "_" or "-",
// that hold an order or confirmation ID, best first.
var orderKeys = []string{"orderid", "ordernumber", "orderno", "orderreference", "confirmationnumber", "confirmationid", "confirmationcode", "bookingreference", "bookingid", "reservationid"}

var (
	// An ID: 1 to 64 letters, digits, "-" or "_", with a digit in it.
	idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	// "Order #123", "order number: ABC-123", "Confirmation no. 77" in
	// text: the word, then a qualifier (number, no., id, ...), "#" or ":",
	// so "order 2 items" names no order.
	textPattern = regexp.MustCompile(`(?i)\b(?:order|confirmation|booking|reservation)\s*(?:(?:id|number|no\.?|code|reference|ref\.?)\s*(?:is\s*)?[:#]?|[:#])\s*#?\s*([A-Za-z0-9][A-Za-z0-9_-]{0,63})\b`)
	tagPattern  = regexp.MustCompile(`(?s)<script\b.*?</script\s*>|<style\b.*?</style\s*>|<[^>]*>`)
	// A path segment after "order(s)", "confirmation" and the like.
	pathPattern = regexp.MustCompile(`(?i)/(?:orders?|confirmations?|bookings?|reservations?|checkout/complete|thank-?you)/([A-Za-z0-9][A-Za-z0-9_-]{0,63})(?:/|$)`)
)

// ValidOrderID reports whether s has the form of an order ID: 1 to 64
// letters, digits, "-" or "_", starting with a letter or digit, with at
// least one digit.
func ValidOrderID(s string) bool { return orderID(s) }

func orderID(s string) bool {
	return idPattern.MatchString(s) && strings.ContainsAny(s, "0123456789")
}

// OrderID finds the order or confirmation ID in a response: a JSON member
// named like one (orderId, order_number, confirmationNumber, ...), then the
// Location header (a path segment after /orders/ or an order-named query
// parameter), then the page text ("Order #1001", "Confirmation number:
// ABC-123"). An ID has 1 to 64 letters, digits, "-" or "_", and at least
// one digit. It reports "" when nothing qualifies.
func OrderID(contentType, location string, body []byte) (id, source string) {
	if strings.Contains(strings.ToLower(contentType), "json") {
		var v any
		d := json.NewDecoder(bytes.NewReader(body))
		d.UseNumber()
		if d.Decode(&v) == nil {
			if id := fromJSON(v, 0); id != "" {
				return id, OrderFromJSON
			}
		}
	}
	if location != "" {
		if u, err := url.Parse(location); err == nil {
			q := u.Query()
			for _, want := range orderKeys {
				for name, vals := range q {
					if normKey(name) == want && orderID(vals[0]) {
						return vals[0], OrderFromLocation
					}
				}
			}
			if m := pathPattern.FindStringSubmatch(u.Path); m != nil && orderID(m[1]) {
				return m[1], OrderFromLocation
			}
		}
	}
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "html") || strings.HasPrefix(ct, "text/") {
		text := html.UnescapeString(tagPattern.ReplaceAllString(string(body), " "))
		for _, m := range textPattern.FindAllStringSubmatch(text, 8) {
			if orderID(m[1]) {
				return m[1], OrderFromText
			}
		}
	}
	return "", ""
}

func normKey(name string) string {
	return strings.NewReplacer("_", "", "-", "").Replace(strings.ToLower(name))
}

func fromJSON(v any, depth int) string {
	if depth > 4 {
		return ""
	}
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	for _, want := range orderKeys {
		for name, x := range m {
			if normKey(name) != want {
				continue
			}
			switch x := x.(type) {
			case string:
				if orderID(x) {
					return x
				}
			case json.Number:
				if s := x.String(); isInteger(s) && orderID(s) {
					return s
				}
			}
		}
	}
	for _, name := range []string{"order", "confirmation", "booking", "data", "result"} {
		for k, x := range m {
			if strings.EqualFold(k, name) {
				if id := fromJSON(x, depth+1); id != "" {
					return id
				}
			}
		}
	}
	return ""
}
