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
var orderKeys = []string{"orderid", "ordernumber", "orderno", "orderreference", "confirmationnumber", "confirmationid", "confirmationcode", "bookingreference", "bookingid", "reservationid", "order"}

var (
	// An ID: 1 to 64 letters, digits, "-" or "_", with a digit in it.
	idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	// "Order #123", "order number: ABC-123", "Confirmation no. 77" in
	// text: the word, then a qualifier (number, no., id, ...) or "#". These
	// are tried first, then the word and ":" alone ("Order: 1001"), so
	// "order 2 items" names no order.
	textPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\b(?:order|confirmation|booking|reservation)\s*(?:(?:id|number|no\.?|code|reference|ref\.?)\s*(?:is\s*)?[:#]?|#)\s*#?\s*([A-Za-z0-9][A-Za-z0-9_-]{0,63})\b`),
		regexp.MustCompile(`(?i)\b(?:order|confirmation|booking|reservation)\s*:\s*#?\s*([A-Za-z0-9][A-Za-z0-9_-]{0,63})\b`),
	}
	// A count after a match ("Order: 2 items", "Booking #2 of 3",
	// "Reservation: 7 nights") means the number is not an ID.
	countAfter = regexp.MustCompile(`(?i)^\s*(?:x\b|×|of\b|items?\b|products?\b|nights?\b|days?\b|weeks?\b|months?\b|guests?\b|people\b|persons?\b|adults?\b|child(?:ren)?\b|rooms?\b|tickets?\b|seats?\b|units?\b|pcs\b|pieces?\b|pages?\b|steps?\b)`)
	// Status words are not IDs, even with a digit glued on.
	statusWords = regexp.MustCompile(`(?i)^(?:pending|confirmed|complete|completed|placed|paid|shipped|cancel+ed|failed|processing|received|status|summary|details|total|step)`)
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

// likelyOrderID is orderID for the finder: it also turns down what looks
// like an access token or session ID rather than an order number (16 or
// more characters, all hex with letters and digits, or upper- and
// lower-case letters mixed with digits) and status words.
func likelyOrderID(s string) bool {
	if !orderID(s) || statusWords.MatchString(s) {
		return false
	}
	if len(s) < 16 {
		return true
	}
	var lower, upper, hexOnly = false, false, true
	for _, c := range s {
		switch {
		case c >= 'a' && c <= 'z':
			lower = true
			hexOnly = hexOnly && c <= 'f'
		case c >= 'A' && c <= 'Z':
			upper = true
			hexOnly = hexOnly && c <= 'F'
		case c >= '0' && c <= '9':
		default:
			hexOnly = false
		}
	}
	if hexOnly && (lower || upper) {
		return false
	}
	return !lower || !upper
}

// OrderID finds the order or confirmation ID in a response: a JSON member
// named like one (orderId, order_number, confirmationNumber, order, ...),
// then the Location header (an order-named query parameter, such as
// ?order= or ?orderId=, or a path segment after /orders/), then the page
// text ("Order #1001", "Confirmation number: ABC-123", then "Order:
// 1001"). An ID has 1 to 64 letters, digits, "-" or "_", and at least one
// digit; a count ("Order: 2 items", "Booking #2 of 3"), a status word or a
// token-like value (likelyOrderID) is not one. With no confident match it
// reports "", and the receipt has no orderId.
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
					if normKey(name) == want && likelyOrderID(vals[0]) {
						return vals[0], OrderFromLocation
					}
				}
			}
			if m := pathPattern.FindStringSubmatch(u.Path); m != nil && likelyOrderID(m[1]) {
				return m[1], OrderFromLocation
			}
		}
	}
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "html") || strings.HasPrefix(ct, "text/") {
		text := html.UnescapeString(tagPattern.ReplaceAllString(string(body), " "))
		for _, p := range textPatterns {
			for _, m := range p.FindAllStringSubmatchIndex(text, 8) {
				id, rest := text[m[2]:m[3]], text[m[3]:min(len(text), m[3]+16)]
				if likelyOrderID(id) && !countAfter.MatchString(rest) {
					return id, OrderFromText
				}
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
				if likelyOrderID(x) {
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
