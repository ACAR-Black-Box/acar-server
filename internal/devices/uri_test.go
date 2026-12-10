package devices

import (
	"net/url"
	"strings"
	"testing"
)

func TestPairingURICarriesVersionAddressTokenAndKey(t *testing.T) {
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i * 8) // 0x00 0x08 … 0xf8
	}

	uri := PairingURI("http://100.64.0.7:8080", "q8nR2yWJ_tokenTOKENtoken-0123456789abcdef", key)

	const want = "acar://pair?v=1&u=http%3A%2F%2F100.64.0.7%3A8080&t=q8nR2yWJ_tokenTOKENtoken-0123456789abcdef&k=AAgQGCAoMDhASFBYYGhweICIkJigqLC4wMjQ2ODo8Pg"
	if uri != want {
		t.Errorf("got  %s\nwant %s", uri, want)
	}
}

func TestPairingURIReadsBackWithEachField(t *testing.T) {
	uri := PairingURI("https://acar.example.com:8443", "tok", []byte{0xff})

	u, err := url.Parse(uri)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme != "acar" || u.Host != "pair" {
		t.Errorf("scheme and host = %q %q, want acar pair", u.Scheme, u.Host)
	}
	q := u.Query()
	if q.Get("u") != "https://acar.example.com:8443" || q.Get("t") != "tok" || q.Get("k") != "_w" || q.Get("v") != "1" {
		t.Errorf("query = %v", q)
	}
	if !strings.HasPrefix(uri, "acar://pair?v=1&") {
		t.Errorf("the version does not come first: %s", uri)
	}
}
