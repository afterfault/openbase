// SPDX-FileCopyrightText: 2026 Afterfault
// SPDX-License-Identifier: AGPL-3.0-only

package receipt

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite testdata")

// vectorKey is the test vector's key: the seed is the bytes 0x00 to 0x1f.
func vectorKey() ed25519.PrivateKey {
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i)
	}
	return ed25519.NewKeyFromSeed(seed)
}

const vectorAgent = "https://bots.example.com/.well-known/http-message-signatures-directory"

func vectorReceipt(t *testing.T, priv ed25519.PrivateKey) Envelope {
	t.Helper()
	choice, err := SealChoice(priv, ChoiceRecord{
		Session: "4f1c2a9e-1b7d-4c6e-9a51-2d3f8e0b7c11", ActionID: "act_0123456789ab",
		SealedAt: "2026-12-01T10:00:02.000Z", Source: SourceAgent,
		Product: "Electric kettle, 1.7 l", Store: "https://shop.example",
		URL: "https://shop.example/p/kettle-17", Agent: Agent{SignatureAgent: vectorAgent},
	})
	if err != nil {
		t.Fatal(err)
	}
	e, err := Sign(priv, Receipt{
		ID: "rcp_00112233445566778899aabbccddeeff", IssuedAt: "2026-12-01T10:00:06.250Z",
		Agent:   Agent{SignatureAgent: vectorAgent},
		Session: "4f1c2a9e-1b7d-4c6e-9a51-2d3f8e0b7c11", ActionID: "act_0123456789ab",
		Confirmation: Confirmation{By: "live-view", At: "2026-12-01T10:00:05.000Z", Shown: Shown{
			Summary: "POST shop.example/checkout (card_number, item, qty)",
			Digest:  Digest([]byte("shown")),
		}},
		Action: Action{Method: "POST", Origin: "https://shop.example",
			RequestDigest: RequestDigest(bytes.Repeat([]byte{7}, SaltBytes), "POST", "https://shop.example/checkout", []byte("item=kettle&qty=1")),
			HeldAt:        "2026-12-01T10:00:01.500Z"},
		Result: Result{Status: 200, CompletedAt: "2026-12-01T10:00:06.000Z", OrderID: "1001", OrderIDSource: OrderFromText},
		Choice: choice,
		Proof:  Proof{Before: Digest([]byte("png")), After: ResponseDigest(200, "", []byte("<h1 id=done>Order #1001 placed</h1>"))},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func vectorKeys(priv ed25519.PrivateKey) KeySet {
	pub := priv.Public().(ed25519.PublicKey)
	return KeySet{Thumbprint(pub): {Public: pub}}
}

func encode(t *testing.T, e Envelope) []byte {
	t.Helper()
	b, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -run TestVector -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s changed:\n%s\nwant\n%s", name, got, want)
	}
}

// TestVector pins the test vector in docs/receipts.md: the key, the
// signing input, and the receipt file.
func TestVector(t *testing.T) {
	priv := vectorKey()
	e := vectorReceipt(t, priv)
	pub := priv.Public().(ed25519.PublicKey)
	jwk, _ := json.MarshalIndent(JWK{Kty: "OKP", Crv: "Ed25519", Kid: Thumbprint(pub), X: base64.RawURLEncoding.EncodeToString(pub)}, "", "  ")
	golden(t, "vector-key.json", append(jwk, '\n'))
	body, err := CanonicalOf(e.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "vector-signing-input.txt", append([]byte(receiptContext), body...))
	golden(t, "vector-receipt.json", encode(t, e))

	stored, err := os.ReadFile(filepath.Join("testdata", "vector-receipt.json"))
	if err != nil {
		t.Fatal(err)
	}
	keyFile, err := os.ReadFile(filepath.Join("testdata", "vector-key.json"))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := ParseKeys(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	v, err := Verify(stored, keys)
	if err != nil {
		t.Fatalf("Verify(test vector): %v", err)
	}
	if v.Receipt.Result.OrderID != "1001" || v.KeyID != Thumbprint(pub) {
		t.Errorf("Verify = %+v", v)
	}
}

// leaves lists the path of every scalar in a JSON tree.
func leaves(v any, path []string, out *[][]string) {
	m, ok := v.(map[string]any)
	if !ok {
		*out = append(*out, path)
		return
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		leaves(m[k], append(append([]string(nil), path...), k), out)
	}
}

func member(tree any, path []string) (map[string]any, string) {
	m := tree.(map[string]any)
	for _, k := range path[:len(path)-1] {
		m = m[k].(map[string]any)
	}
	return m, path[len(path)-1]
}

// nudge changes a value but keeps its form, so only a signature can tell:
// a digit becomes another digit, a letter another letter.
func nudge(v any) any {
	switch v := v.(type) {
	case int64:
		return v + 1
	case string:
		b := []byte(v)
		for i := len(b) - 1; i >= 0; i-- {
			switch c := b[i]; {
			case c >= '0' && c <= '8', c >= 'a' && c <= 'y', c >= 'A' && c <= 'Y':
				b[i]++
				return string(b)
			case c == '9', c == 'z', c == 'Z':
				b[i]--
				return string(b)
			}
		}
		return v + "x"
	}
	return fmt.Sprint(v, "x")
}

// TestTamperEveryField changes each field of the test vector in turn,
// removes each one, and adds members, and checks Verify refuses each copy.
func TestTamperEveryField(t *testing.T) {
	priv := vectorKey()
	keys := vectorKeys(priv)
	file := encode(t, vectorReceipt(t, priv))
	if _, err := Verify(file, keys); err != nil {
		t.Fatal(err)
	}
	tree, err := Parse(file)
	if err != nil {
		t.Fatal(err)
	}
	var paths [][]string
	leaves(tree, nil, &paths)
	if len(paths) < 35 {
		t.Fatalf("only %d fields", len(paths))
	}
	for _, p := range paths {
		name := strings.Join(p, ".")
		for _, mode := range []string{"change", "remove"} {
			t.Run(mode+"/"+name, func(t *testing.T) {
				copyTree, _ := Parse(file)
				m, k := member(copyTree, p)
				if mode == "change" {
					m[k] = nudge(m[k])
				} else {
					delete(m, k)
				}
				data, err := Canonical(copyTree)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := Verify(data, keys); !errors.Is(err, ErrInvalid) {
					t.Fatalf("Verify accepted the receipt with %s %sd (err %v)", name, mode, err)
				}
			})
		}
	}
	for _, p := range [][]string{{"x"}, {"receipt", "x"}, {"receipt", "result", "x"}, {"receipt", "choice", "record", "x"}, {"signature", "x"}} {
		t.Run("add/"+strings.Join(p, "."), func(t *testing.T) {
			copyTree, _ := Parse(file)
			m, k := member(copyTree, p)
			m[k] = "1"
			data, _ := Canonical(copyTree)
			if _, err := Verify(data, keys); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Verify accepted an added member %v (err %v)", p, err)
			}
		})
	}
}

func TestVerifyRefuses(t *testing.T) {
	priv := vectorKey()
	e := vectorReceipt(t, priv)
	file := encode(t, e)
	other := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, 32))
	pub := priv.Public().(ed25519.PublicKey)
	kid := Thumbprint(pub)
	issued, _ := ParseTime(e.Receipt.IssuedAt)
	cases := map[string]struct {
		data []byte
		keys KeySet
	}{
		"no key":         {file, KeySet{}},
		"another key":    {file, vectorKeys(other)},
		"key mislabeled": {file, KeySet{kid: {Public: other.Public().(ed25519.PublicKey)}}},
		"key expired":    {file, KeySet{kid: {Public: pub, Expires: issued}}},
		"key not yet":    {file, KeySet{kid: {Public: pub, NotBefore: issued.Add(time.Second)}}},
		"duplicate":      {bytes.Replace(file, []byte(`"receipt": {`), []byte(`"receipt": {"id": "rcp_00112233445566778899aabbccddeeff",`), 1), vectorKeys(priv)},
		"float":          {bytes.Replace(file, []byte(`"status": 200`), []byte(`"status": 200.0`), 1), vectorKeys(priv)},
		"trailing":       {append(append([]byte(nil), file...), "{}"...), vectorKeys(priv)},
		"not json":       {[]byte("receipt"), vectorKeys(priv)},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := Verify(c.data, c.keys); !errors.Is(err, ErrInvalid) {
				t.Fatalf("Verify = %v, want ErrInvalid", err)
			}
		})
	}

	// A receipt re-signed by another key, with that key in the set, still
	// fails: its choice record was sealed by a key not in the set.
	resigned, err := Sign(other, e.Receipt)
	if err == nil {
		if _, err := Verify(encode(t, resigned), vectorKeys(other)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("Verify accepted a choice sealed by an unknown key: %v", err)
		}
	}
	// A choice of another action cannot be moved onto this receipt.
	r := e.Receipt
	r.ActionID = "act_ba9876543210"
	if _, err := Sign(priv, r); err == nil {
		t.Fatal("Sign accepted a choice record of another action")
	}
}

func TestSignChecksTimes(t *testing.T) {
	priv := vectorKey()
	r := vectorReceipt(t, priv).Receipt
	r.Confirmation.At = "2026-12-01T10:00:01.000Z" // before the hold
	if _, err := Sign(priv, r); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Sign = %v, want ErrInvalid", err)
	}
	if _, err := ParseTime("2026-12-01T10:00:01Z"); err == nil {
		t.Error("ParseTime accepted a time without milliseconds")
	}
}

func TestCanonical(t *testing.T) {
	cases := map[string]string{
		// RFC 8785 section 3.2.3: members sorted by UTF-16 code units.
		`{"\u20ac":"Euro Sign","\r":"Carriage Return","\ufb33":"Hebrew Letter Dalet With Dagesh","1":"One","\ud83d\ude00":"Emoji: Grinning Face","\u0080":"Control","\u00f6":"Latin Small Letter O With Diaeresis"}`: "{\"\\r\":\"Carriage Return\",\"1\":\"One\",\"\u0080\":\"Control\",\"\u00f6\":\"Latin Small Letter O With Diaeresis\",\"\u20ac\":\"Euro Sign\",\"\U0001f600\":\"Emoji: Grinning Face\",\"\ufb33\":\"Hebrew Letter Dalet With Dagesh\"}",
		`{ "b" : [1, true, null, "<&>"], "a": {"\u0001": "\u001f\t\"\\/"} }`: `{"a":{"\u0001":"\u001f\t\"\\/"},"b":[1,true,null,"<&>"]}`,
		`-9007199254740991`: `-9007199254740991`,
	}
	for in, want := range cases {
		v, err := Parse([]byte(in))
		if err != nil {
			t.Fatalf("Parse(%s): %v", in, err)
		}
		got, err := Canonical(v)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("Canonical(%s)\n got %s\nwant %s", in, got, want)
		}
	}
	for _, bad := range []string{`{"a":1,"a":2}`, `1.5`, `1e3`, `-0`, `9007199254740992`, `"\ud800"`, `"\ufffd"`, "\"\xff\"", `[1] [2]`, strings.Repeat("[", 40) + strings.Repeat("]", 40)} {
		if _, err := Parse([]byte(bad)); !errors.Is(err, ErrMalformed) {
			t.Errorf("Parse(%q) = %v, want ErrMalformed", bad, err)
		}
	}
}

func TestOrderID(t *testing.T) {
	cases := []struct {
		ctype, location, body, id, source string
	}{
		{"application/json", "", `{"orderId":"A-10042","status":"ok"}`, "A-10042", OrderFromJSON},
		{"application/json; charset=utf-8", "", `{"order":{"order_number":77001}}`, "77001", OrderFromJSON},
		{"application/json", "", `{"data":{"confirmationNumber":"QX7Y9Z"}}`, "QX7Y9Z", OrderFromJSON},
		{"text/html", "/orders/88123/thanks", "", "88123", OrderFromLocation},
		{"", "https://shop.example/done?order_id=55501&x=1", "", "55501", OrderFromLocation},
		{"text/html", "", "<h1 id=done>Order #1001 placed</h1>", "1001", OrderFromText},
		{"text/html; charset=utf-8", "", "<p>Your confirmation number is: <b>ZK-4410</b></p>", "ZK-4410", OrderFromText},
		{"text/html", "", "<script>var order = 'x123'</script><p>Thanks for your order</p>", "", ""},
		{"text/html", "", "<p>Order placed</p>", "", ""},
		{"application/json", "", `{"orderId":"pending"}`, "", ""},
		{"image/png", "", "Order #1001", "", ""},
		{"text/html", "", "<h1 id=done>Order #7 placed</h1>", "7", OrderFromText},
		{"text/html", "", "<p>Your order 2 items ships today</p>", "", ""},
		{"text/html", "", "<p>Order number ABCDEF</p>", "", ""},
	}
	for _, c := range cases {
		id, source := OrderID(c.ctype, c.location, []byte(c.body))
		if id != c.id || source != c.source {
			t.Errorf("OrderID(%q, %q, %q) = %q, %q; want %q, %q", c.ctype, c.location, c.body, id, source, c.id, c.source)
		}
	}
}

func TestKeys(t *testing.T) {
	priv := vectorKey()
	pub := priv.Public().(ed25519.PublicKey)
	x := base64.RawURLEncoding.EncodeToString(pub)
	dir := `{"keys":[{"kty":"RSA","n":"x","e":"AQAB"},{"kty":"OKP","crv":"Ed25519","kid":"` + Thumbprint(pub) + `","x":"` + x + `","use":"sig","nbf":1700000000,"exp":1900000000}]}`
	keys, err := ParseKeys([]byte(dir))
	if err != nil {
		t.Fatal(err)
	}
	k, ok := keys[Thumbprint(pub)]
	if !ok || len(keys) != 1 || k.NotBefore.Unix() != 1700000000 || k.Expires.Unix() != 1900000000 {
		t.Fatalf("ParseKeys = %+v", keys)
	}
	if _, err := ParseKeys([]byte(`{"kty":"OKP","crv":"Ed25519","kid":"wrong","x":"` + x + `"}`)); err == nil {
		t.Error("ParseKeys accepted a kid that is not the thumbprint")
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != WellKnownDirectory {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(dir))
	}))
	defer srv.Close()
	if _, err := FetchKeys(t.Context(), srv.Client(), srv.URL, false); err == nil {
		t.Error("FetchKeys fetched over http without allowHTTP")
	}
	got, err := FetchKeys(t.Context(), srv.Client(), srv.URL, true)
	if err != nil || len(got) != 1 {
		t.Fatalf("FetchKeys = %v, %v", got, err)
	}
}

func TestTextDropsControls(t *testing.T) {
	for in, want := range map[string]string{"a\u202eb": "ab", "a\u0085b": "ab", "a\x00b\x7f": "ab", "a\u2067b\u200f": "ab", "Kettle, 1.7 l": "Kettle, 1.7 l", "caf\u00e9": "caf\u00e9"} {
		if got := Text(in, 64); got != want {
			t.Errorf("Text(%q) = %q, want %q", in, got, want)
		}
	}
	if ValidOrderID("1\u202e2") || ValidOrderID("") || ValidOrderID("ABC") || !ValidOrderID("A-1001") {
		t.Fatal("ValidOrderID")
	}
}
