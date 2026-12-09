package mail

import (
	"fmt"
	"strconv"
	"strings"
)

// OAuth2 logins (contract 0091 §2): SASL XOAUTH2 (Google, Microsoft) and OAUTHBEARER (RFC 7628) carry an access
// token instead of a password. The token is sent only inside the SASL response, only after TLS, and never logged.

// Login mechanisms of Credentials.Mechanism.
const (
	MechPassword    = "password" // IMAP LOGIN, POP3 USER/PASS, SMTP AUTH PLAIN or LOGIN (the default)
	MechXOAUTH2     = "xoauth2"
	MechOAuthBearer = "oauthbearer"
)

// bearer reports an OAuth2 login.
func (c Credentials) bearer() bool {
	return c.Mechanism == MechXOAUTH2 || c.Mechanism == MechOAuthBearer
}

// saslName is the mechanism's name on the wire.
func (c Credentials) saslName() string {
	if c.Mechanism == MechOAuthBearer {
		return "OAUTHBEARER"
	}
	return "XOAUTH2"
}

// saslCancel answers a server's error challenge so that it sends its final refusal: an empty response for XOAUTH2,
// %x01 for OAUTHBEARER (RFC 7628 §3.2.3).
func (c Credentials) saslCancel() []byte {
	if c.Mechanism == MechOAuthBearer {
		return []byte{0x01}
	}
	return []byte{}
}

// SASLResponse is the initial response (before base64) of an OAuth2 login to server s:
// XOAUTH2 "user=<user>\x01auth=Bearer <token>\x01\x01", OAUTHBEARER "n,a=<user>,\x01host=..\x01port=..\x01auth=Bearer
// <token>\x01\x01". The connector runtime also uses it to teach the scrubber the forms it must hide.
func SASLResponse(c Credentials, s Server) ([]byte, error) {
	if !c.bearer() {
		return nil, fmt.Errorf("%w: mechanism %q is not an OAuth2 login", ErrConfig, c.Mechanism)
	}
	if c.Username == "" {
		return nil, fmt.Errorf("%w: an OAuth2 login needs a user name", ErrConfig)
	}
	if c.Token == "" {
		return nil, fmt.Errorf("%w: an OAuth2 login needs an access token", ErrConfig)
	}
	if strings.ContainsAny(c.Username, "\x00\x01\r\n") || strings.ContainsAny(c.Token, "\x00\x01\r\n ") {
		return nil, fmt.Errorf("%w: the user name or access token has a control character", ErrConfig)
	}
	if c.Mechanism == MechOAuthBearer {
		user := strings.NewReplacer("=", "=3D", ",", "=2C").Replace(c.Username)
		return []byte("n,a=" + user + ",\x01host=" + s.Host + "\x01port=" + strconv.Itoa(s.Port) + "\x01auth=Bearer " + c.Token + "\x01\x01"), nil
	}
	return []byte("user=" + c.Username + "\x01auth=Bearer " + c.Token + "\x01\x01"), nil
}

// bearerClient is the client side of XOAUTH2 or OAUTHBEARER for go-sasl (IMAP) and net/smtp. A challenge after the
// initial response is the server's error status: it is answered once with saslCancel, and remembered (refused) so
// the caller reports mail_auth whatever the final reply looks like.
type bearerClient struct {
	cred    Credentials
	ir      []byte
	refused bool
}

func newBearer(c Credentials, s Server) (*bearerClient, error) {
	ir, err := SASLResponse(c, s)
	if err != nil {
		return nil, err
	}
	return &bearerClient{cred: c, ir: ir}, nil
}

// Start (go-sasl).
func (b *bearerClient) Start() (string, []byte, error) { return b.cred.saslName(), b.ir, nil }

// Next (go-sasl): the error challenge is answered once; another one ends the exchange.
func (b *bearerClient) Next(challenge []byte) ([]byte, error) {
	if b.refused {
		return nil, fmt.Errorf("%w: unexpected second challenge", ErrAuth)
	}
	b.refused = true
	return b.cred.saslCancel(), nil
}
