package handler

import "testing"

// The extra value_check workers come from the half of the pool the lease
// slots may use and leave the other half to the API requests.
func TestLeaseJobExtraConns(t *testing.T) {
	cases := []struct {
		maxConns int32
		slots    int
		want     int
	}{
		{40, 2, 16}, // the default pool and concurrency
		{40, 10, 0}, // every slot the pool allows
		{20, 2, 6},
		{16, 4, 0},
		{4, 2, 0}, // a 4-CPU pool: the minimum 2 slots already exceed the pool bound
		{0, 2, 0}, // no pool size known
	}
	for _, c := range cases {
		got := leaseJobExtraConns(c.maxConns, c.slots)
		if got != c.want {
			t.Errorf("leaseJobExtraConns(%d, %d) = %d, want %d", c.maxConns, c.slots, got, c.want)
		}
		if c.maxConns > 0 && c.slots*leaseJobConnsPerSlot/2+got > max(int(c.maxConns)/2, c.slots*leaseJobConnsPerSlot/2) {
			t.Errorf("pool %d, %d slots: lease jobs may use more than half the pool", c.maxConns, c.slots)
		}
		// The slots the runner would really have for this pool.
		if n := boundLeaseJobConcurrency(c.slots, c.maxConns); c.maxConns > 0 && leaseJobExtraConns(c.maxConns, n) > int(c.maxConns)/2 {
			t.Errorf("pool %d: extra beyond half the pool", c.maxConns)
		}
	}
}
