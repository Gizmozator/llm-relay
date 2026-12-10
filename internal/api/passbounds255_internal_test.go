// #255 ride-along for C.34 (fix-before-test inversion, the #229/#246
// pattern, disclosed): the derived rejection texts do not exist pre-fix, so
// the identity legs ride WITH the fix. The wire-level and no-literal legs
// were pinned RED in passbounds255_test.go before any production edit.
// These arms kill the mutant class the shape leg cannot see alone: a
// re-baked literal replacing a derived var definition (the var still exists,
// the wire text still derives from IT — only the derivation is gone).
package api

import (
	"fmt"
	"strings"
	"testing"
)

func TestPasswordBoundTextsDeriveFromConstants(t *testing.T) {
	wants := []struct {
		got, want string
	}{
		{errNewPasswordTooShort, fmt.Sprintf("new password must be at least %d bytes", minPassBytes)},
		{errNewPasswordTooLong, fmt.Sprintf("new password must be at most %d bytes", maxPassBytes)},
		{errCreateUserFormPassShort, fmt.Sprintf("username required; password must be at least %d bytes", minPassBytes)},
		{errPasswordTooShort, fmt.Sprintf("password must be at least %d bytes", minPassBytes)},
		{errPasswordTooLong, fmt.Sprintf("password must be at most %d bytes", maxPassBytes)},
	}
	for _, w := range wants {
		if w.got != w.want {
			t.Errorf("rejection text = %q, want the constant-derived %q (#255)", w.got, w.want)
		}
	}
	// The unit honesty both directions: the checks count BYTES (len()), so no
	// password text may claim characters.
	for _, s := range []string{errNewPasswordTooShort, errCreateUserFormPassShort, errPasswordTooShort} {
		if strings.Contains(s, "characters") {
			t.Errorf("floor text claims characters while the check counts bytes: %q (#255)", s)
		}
	}
}
