// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package receipt

import "testing"

// The order-ID finder's cases from the PR #42 review: counts, status words
// and tokens are not IDs, and ?order= is read as documented.
func TestOrderIDReview(t *testing.T) {
	for _, c := range []struct{ name, ctype, loc, body, want string }{
		{"?order=", "", "https://shop.test/done?order=A-1001", "", "A-1001"},
		{"?orderId=", "", "https://shop.test/done?orderId=A-1001", "", "A-1001"},
		{"/orders/ID", "", "https://shop.test/orders/A-1001", "", "A-1001"},
		{"/thank-you/ID", "", "https://shop.test/thank-you/A-1001", "", "A-1001"},
		{"json order.id", "application/json", "", `{"order":{"id":"1001"}}`, ""},
		{"json order", "application/json", "", `{"order":"1001"}`, "1001"},
		{"text Order #1001", "text/html", "", "<p>Order #1001 placed</p>", "1001"},
		{"count, then the number", "text/html", "", "<p>Order: 2 items, total 30 USD</p><p>Order number 77881</p>", "77881"},
		{"Order: 1001", "text/html", "", "<p>Order: 1001</p>", "1001"},
		{"Reservation: 7 nights", "text/html", "", "<p>Reservation: 7 nights</p>", ""},
		{"Booking #2 of 3", "text/html", "", "<p>Booking #2 of 3 confirmed</p>", ""},
		{"status word", "text/html", "", "<p>Order: confirmed2</p>", ""},
		{"order-status token", "", "https://shop.test/5512/orders/9f3c2a1b7d4e5f60718293a4b5c6d7e8/authenticate?key=abc", "", ""},
		{"session ID in path", "", "https://shop.test/checkout/complete/cs_live_a1B2c3D4e5F6g7H8", "", ""},
		{"hex token in text", "text/html", "", "<div>Confirmation code: 4f9a8b7c6d5e4f3a2b1c</div>", ""},
		{"long numeric order", "text/html", "", "<div>Order number: 1234567890123456</div>", "1234567890123456"},
	} {
		if id, _ := OrderID(c.ctype, c.loc, []byte(c.body)); id != c.want {
			t.Errorf("%s: got %q, want %q", c.name, id, c.want)
		}
	}
}
