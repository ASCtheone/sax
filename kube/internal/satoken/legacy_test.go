package satoken

import "testing"

func legacyClaims() LegacyClaims {
	return LegacyClaims{Issuer: LegacyIssuer, Subject: "system:serviceaccount:ns:robot", Namespace: "ns",
		SecretName: "robot-token", ServiceAccountName: "robot", ServiceAccountUID: "sa-uid"}
}

func TestLegacy(t *testing.T) {
	k := testKey(t)
	tok, err := SignLegacy(k, legacyClaims())
	if err != nil {
		t.Fatal(err)
	}
	if KeyIDOf(tok) != KeyID(&k.PublicKey) {
		t.Fatalf("kid %q", KeyIDOf(tok))
	}
	c, err := VerifyLegacy(&k.PublicKey, tok)
	if err != nil || c != legacyClaims() {
		t.Fatalf("%+v %v", c, err)
	}
	// another key, a bound token, claims missing
	if _, err := VerifyLegacy(&testKey(t).PublicKey, tok); err == nil {
		t.Error("another key verified it")
	}
	bound, _ := Sign(k, claims())
	if _, err := VerifyLegacy(&k.PublicKey, bound); err == nil {
		t.Error("a bound token passed as legacy")
	}
	c = legacyClaims()
	c.SecretName = ""
	tok, _ = SignLegacy(k, c)
	if _, err := VerifyLegacy(&k.PublicKey, tok); err == nil {
		t.Error("no secret name")
	}
	for _, bad := range []string{"", "x", "!!.x.y"} {
		if KeyIDOf(bad) != "" {
			t.Errorf("kid of %q", bad)
		}
	}
}
