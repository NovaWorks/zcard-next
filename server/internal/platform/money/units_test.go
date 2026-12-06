package money

import "testing"

func TestFiveDecimalUnits(t *testing.T) {
	for _, tc := range []struct {
		value string
		units int64
	}{{"0.03960", 3960}, {"0.039996", 4000}, {"0.00001", 1}, {"1", 100000}, {"0.396", 39600}} {
		u, e := DecimalUnits(tc.value)
		if e != nil || u != tc.units {
			t.Fatalf("%s: %d %v", tc.value, u, e)
		}
	}
	for _, bad := range []string{"-0.01", "NaN", "1e999", "99999999999999999999999"} {
		if _, e := DecimalUnits(bad); e == nil {
			t.Fatal("accepted", bad)
		}
	}
	if FormatUnits(3960) != "0.03960" || CeilCents(3960) != 4 || ResolveUnits(0, 4) != 4000 {
		t.Fatal("unit boundary")
	}
}
