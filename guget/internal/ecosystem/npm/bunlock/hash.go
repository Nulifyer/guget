package bunlock

import (
	"encoding/binary"
	"math/bits"
)

// bun hashes a package name with wyhash 0.11 (its string hash), and the
// keys of an integer-keyed map with the newer wyhash. Both with seed 0.

var wyPrimes = [5]uint64{0xa0761d6478bd642f, 0xe7037ed1a0b428db, 0x8ebc6af09c88c6e3, 0x589965cc75374cc3, 0x1d8e4e27c47d124f}

// le reads n bytes of b, little-endian.
func le(b []byte, n int) uint64 {
	var v uint64
	for i := n - 1; i >= 0; i-- {
		v = v<<8 | uint64(b[i])
	}
	return v
}

// swapped8 is two 4-byte reads with the first in the high half.
func swapped8(b []byte) uint64 { return le(b, 4)<<32 | le(b[4:], 4) }

func mum(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	return hi ^ lo
}

func mix0(a, b, seed uint64) uint64 { return mum(a^seed^wyPrimes[0], b^seed^wyPrimes[1]) }
func mix1(a, b, seed uint64) uint64 { return mum(a^seed^wyPrimes[2], b^seed^wyPrimes[3]) }

// tailWord is the 1 to 8 bytes of b as wyhash 0.11 folds them.
func tailWord(b []byte) uint64 {
	switch len(b) {
	case 1, 2, 4:
		return le(b, len(b))
	case 3:
		return le(b, 2)<<8 | le(b[2:], 1)
	case 5:
		return le(b, 4)<<8 | le(b[4:], 1)
	case 6:
		return le(b, 4)<<16 | le(b[4:], 2)
	case 7:
		return le(b, 4)<<24 | le(b[4:], 2)<<8 | le(b[6:], 1)
	}
	return swapped8(b)
}

// wyhash11 is wyhash 0.11's one-shot hash.
func wyhash11(seed uint64, in []byte) uint64 {
	n := len(in)
	for len(in) >= 32 {
		seed = mix0(le(in, 8), le(in[8:], 8), seed) ^ mix1(le(in[16:], 8), le(in[24:], 8), seed)
		in = in[32:]
	}
	switch r := len(in); {
	case r == 0:
	case r <= 8:
		seed = mix0(tailWord(in), wyPrimes[4], seed)
	case r < 16:
		seed = mix0(swapped8(in), tailWord(in[8:]), seed)
	case r == 16:
		seed = mix0(swapped8(in), swapped8(in[8:]), seed)
	default:
		var tail uint64
		if rest := in[16:]; len(rest) < 8 {
			tail = mix1(tailWord(rest), wyPrimes[4], seed)
		} else if len(rest) == 8 {
			tail = mix1(swapped8(rest), wyPrimes[4], seed)
		} else {
			tail = mix1(swapped8(rest), tailWord(rest[8:]), seed)
		}
		seed = mix0(swapped8(in), swapped8(in[8:]), seed) ^ tail
	}
	return mum(seed^uint64(n), wyPrimes[4])
}

// nameHash is bun's hash of a package name.
func nameHash(name string) uint64 { return wyhash11(0, []byte(name)) }

func wyMix(a, b uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	return lo ^ hi
}

// wyhashU64 is the newer wyhash, seed 0, of v's 8 little-endian bytes:
// the hash of an integer key.
func wyhashU64(v uint64) uint64 {
	var in [8]byte
	binary.LittleEndian.PutUint64(in[:], v)
	s0 := wyMix(wyPrimes[0], wyPrimes[1])
	a := le(in[:], 4)<<32 | le(in[4:], 4)
	b := le(in[4:], 4)<<32 | le(in[:], 4)
	a ^= wyPrimes[1]
	b ^= s0
	hi, lo := bits.Mul64(a, b)
	return wyMix(lo^wyPrimes[0]^8, hi^wyPrimes[1])
}

// slotMap is the order of the integer-keyed hash map bun writes
// trustedDependencies from: open addressing, linear probing, a power of
// two of at least 8 slots, grown at 80% load, and grown before every
// lookup that would leave no room for one more key.
type slotMap struct {
	used      []bool
	keys      []uint64
	vals      []string
	size      int
	available int
}

func capacityFor(size int) int {
	c := size*100/80 + 1
	p := 1
	for p < c {
		p <<= 1
	}
	return p
}

func (m *slotMap) load() int { return len(m.used)*80/100 - m.available }

func (m *slotMap) growIfNeeded(n int) {
	if n <= m.available {
		return
	}
	newCap := max(capacityFor(m.load()+n), 8)
	old := *m
	*m = slotMap{used: make([]bool, newCap), keys: make([]uint64, newCap), vals: make([]string, newCap), available: newCap * 80 / 100}
	for i := range old.used {
		if old.used[i] {
			m.place(old.keys[i], old.vals[i])
		}
	}
}

func (m *slotMap) place(k uint64, v string) {
	mask := len(m.used) - 1
	i := int(wyhashU64(k)) & mask
	for m.used[i] {
		i = (i + 1) & mask
	}
	m.used[i], m.keys[i], m.vals[i] = true, k, v
	m.available--
	m.size++
}

// reserve makes room for n more keys.
func (m *slotMap) reserve(n int) {
	if n > 0 {
		m.growIfNeeded(n)
	}
}

// put adds k unless it is there.
func (m *slotMap) put(k uint64, v string) {
	m.growIfNeeded(1)
	mask := len(m.used) - 1
	for i := int(wyhashU64(k)) & mask; m.used[i]; i = (i + 1) & mask {
		if m.keys[i] == k {
			return
		}
	}
	m.place(k, v)
}

// values are the map's values in slot order.
func (m *slotMap) values() []string {
	var out []string
	for i, u := range m.used {
		if u {
			out = append(out, m.vals[i])
		}
	}
	return out
}
