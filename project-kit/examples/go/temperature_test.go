package temperature

import "testing"

func TestCelsiusToFahrenheit(t *testing.T) {
	for celsius, want := range map[float64]float64{-40: -40, 0: 32, 100: 212} {
		if got := CelsiusToFahrenheit(celsius); got != want {
			t.Errorf("CelsiusToFahrenheit(%v) = %v, want %v", celsius, got, want)
		}
	}
}
