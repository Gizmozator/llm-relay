// Key-shape unit tests for the tier-2 pair key (#40): the username half is
// attacker-controlled, so the key builder must bound its size while keeping
// it a deterministic per-(ip,username) identity.
package api

import "testing"

func TestLockoutKeyShape(t *testing.T) {
	if got := lockoutKey("1.2.3.4", "alice"); got != "1.2.3.4\x00alice" {
		t.Errorf("short name key = %q, want the raw pair", got)
	}
	// Exactly at the bound: still raw (no gratuitous hashing).
	name := string(make([]byte, lockoutNameMax))
	if got := lockoutKey("ip", name); got != "ip\x00"+name {
		t.Error("name at the size bound must pass through raw")
	}
	long := ""
	for i := 0; i < 4096; i++ {
		long += "x"
	}
	k1, k2 := lockoutKey("1.2.3.4", long), lockoutKey("1.2.3.4", long)
	if k1 != k2 {
		t.Error("long-name key is not deterministic")
	}
	if len(k1) > 128 {
		t.Errorf("long-name key length = %d, want bounded (hashed form)", len(k1))
	}
	if k1 == "1.2.3.4\x00"+long {
		t.Error("long name was not normalized")
	}
	// Different long names must not collide, and the same long name from a
	// different IP must differ.
	if lockoutKey("1.2.3.4", long+"a") == k1 {
		t.Error("distinct long names collided in the key")
	}
	if lockoutKey("5.6.7.8", long) == k1 {
		t.Error("distinct IPs collided in the key")
	}
}
