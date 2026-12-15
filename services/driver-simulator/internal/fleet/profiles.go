package fleet

import (
	"fmt"
	"strconv"
	"strings"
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
