package fleet

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/day0ops/hail/pkg/events"
)

var (
	firstNames = []string{"Ava", "Liam", "Noor", "Mateo", "Priya", "Jonas", "Mei", "Omar", "Sofia", "Kai", "Lena", "Diego", "Amara", "Theo", "Yuki"}
	lastNames  = []string{"Nguyen", "Garcia", "Patel", "Kim", "Silva", "Cohen", "Okafor", "Lee", "Rossi", "Haddad", "Larsen", "Cruz", "Tanaka"}
	cars       = []string{"Toyota Prius", "Honda Accord", "Tesla Model 3", "Hyundai Ioniq", "Ford Fusion", "Nissan Leaf", "Chevrolet Bolt", "Kia Niro"}
	colors     = []string{"White", "Black", "Silver", "Blue", "Red", "Grey", "Green"}
)

// DriverID returns the deterministic ID of the driver at zero-based index i.
func DriverID(i int) string { return fmt.Sprintf("drv-%03d", i+1) }

// driverIndex is the inverse of DriverID; ok is false for foreign IDs.
func driverIndex(id string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(id, "drv-"))
	if err != nil || !strings.HasPrefix(id, "drv-") || n < 1 {
		return 0, false
	}
	return n - 1, true
}

// ProfileFor returns the deterministic rider-facing profile of the driver at
// zero-based index i, with a rating in [4.6, 5.0].
func ProfileFor(i int) events.DriverProfile {
	letters := func(n int) string {
		return string([]byte{byte('A' + n%26), byte('A' + (n/26)%26), byte('A' + (n/676)%26)})
	}
	return events.DriverProfile{
		Name:   firstNames[i%len(firstNames)] + " " + lastNames[(i*7+i/len(firstNames))%len(lastNames)],
		Rating: math.Round((4.6+float64(i*3%5)/10)*10) / 10,
		Car:    cars[i%len(cars)],
		Color:  colors[(i*5+i/len(cars))%len(colors)],
		Plate:  fmt.Sprintf("%d%s%03d", 4+i%5, letters(i*37+11), (i*53)%1000),
	}
}
