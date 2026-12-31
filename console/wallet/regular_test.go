//go:build !js

package wallet

import (
	"testing"
	"time"
)

func TestRegularDates(t *testing.T) {
	from := time.Date(2027, 1, 31, 9, 30, 0, 0, time.UTC).Unix()
	for _, c := range []struct {
		every string
		n     int
		want  string
	}{
		{"day", 0, "2027-01-31 09:30"}, {"day", 1, "2027-02-01 09:30"}, {"week", 3, "2027-02-21 09:30"}, {"2weeks", 2, "2027-02-28 09:30"},
		{"month", 0, "2027-01-31 09:30"}, {"month", 1, "2027-02-28 09:30"}, {"month", 2, "2027-03-31 09:30"}, {"month", 13, "2028-02-29 09:30"}, {"month", 12, "2028-01-31 09:30"},
	} {
		if got := RegularAt(from, c.every, c.n).Format("2006-01-02 15:04"); got != c.want {
			t.Errorf("%s, %d later: %s, want %s", c.every, c.n, got, c.want)
		}
	}
}
