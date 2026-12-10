package devices

import (
	"encoding/base64"
	"net/url"
)

// PairingURI is what the pairing QR code holds: the format's version first,
// then the address the phone will use, the single-use pairing token and the
// server's public key, so that nobody on a plain HTTP link can swap the key
// for theirs (ADR 0003).
func PairingURI(address, token string, publicKey []byte) string {
	return "acar://pair?v=1" +
		"&u=" + url.QueryEscape(address) +
		"&t=" + url.QueryEscape(token) +
		"&k=" + base64.RawURLEncoding.EncodeToString(publicKey)
}
