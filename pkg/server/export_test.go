package server

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/cheetahbyte/soma/pkg/wire"
)

// TokenHandler serves s behind one fixed bearer token, standing in for
// Multi's authentication in tests of the per-user server.
func TokenHandler(s *Server, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(wire.HeaderProtocol, strconv.Itoa(wire.Version))
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
			writeError(w, http.StatusUnauthorized, false, errors.New("soma: invalid server token"))
			return
		}
		s.handle(w, r.WithContext(withAuthIdentity(r.Context(), authIdentity{User: s.o.User, Client: "test"})))
	})
}

// TestIssuer is the OIDC issuer of accounts made by AddTestUser.
const TestIssuer = "https://idp.test"

// AddTestUser creates the account that a first SSO sign-in as name creates,
// and returns a client token for it.
func AddTestUser(root, name string) (string, error) {
	got, err := OIDCUser(root, TestIssuer, name+"-subject", name)
	if err != nil {
		return "", err
	}
	if got != name {
		return "", fmt.Errorf("account is %q, want %q", got, name)
	}
	_, tok, err := MintToken(UserDir(root, name), "test", "", 0)
	return tok, err
}
