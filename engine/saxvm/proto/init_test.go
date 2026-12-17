package proto

import (
	"strings"
	"testing"
	"time"
)

func TestSetupInitModes(t *testing.T) {
	for _, mode := range []string{"", InitSystemd} {
		if err := (Setup{Init: mode}).Validate(); err != nil {
			t.Errorf("init %q: %v", mode, err)
		}
	}
	err := Setup{Init: "openrc"}.Validate()
	if err == nil || !strings.Contains(err.Error(), "openrc") {
		t.Fatalf("an unknown init was accepted: %v", err)
	}
}

func TestTimeRoundTrip(t *testing.T) {
	now := time.Unix(1797465600, 123456789)
	got, err := Time(TimeBytes(now))
	if err != nil || !got.Equal(now) {
		t.Fatalf("got %v %v, want %v", got, err, now)
	}
}

func TestTimeRefusesNonsense(t *testing.T) {
	for name, b := range map[string][]byte{
		"short":      {1, 2, 3},
		"before2020": TimeBytes(time.Unix(0, 0)),
		"negative":   TimeBytes(time.Unix(-5, 0)),
	} {
		if _, err := Time(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
