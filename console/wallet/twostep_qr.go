package wallet

// A small QR code maker, for two-step sign-in's setup (watchtower/twostep.go):
// an authenticator app scans the code instead of the setup key being typed. The
// extension's small window shows the wallet's addresses with it (QRAPI).
// Byte mode, error correction level M, versions 1 to 10 (up to 213 bytes),
// written from the QR code standard (ISO/IEC 18004); no outside library.

import (
	"errors"
	"fmt"
	"strings"

	"castlekeep-console/basics"
	"castlekeep-console/door"
	http "castlekeep-console/nethttp"
)

// qrVersions: for each version (1-10) at level M, the error correction
// codewords per block and the data codewords of each block.
var qrVersions = [11]struct {
	ec     int
	blocks []int
	align  []int
}{
	{},
	{10, []int{16}, nil},
	{16, []int{28}, []int{6, 18}},
	{26, []int{44}, []int{6, 22}},
	{18, []int{32, 32}, []int{6, 26}},
	{24, []int{43, 43}, []int{6, 30}},
	{16, []int{27, 27, 27, 27}, []int{6, 34}},
	{18, []int{31, 31, 31, 31}, []int{6, 22, 38}},
	{22, []int{38, 38, 39, 39}, []int{6, 24, 42}},
	{22, []int{36, 36, 36, 37, 37}, []int{6, 26, 46}},
	{26, []int{43, 43, 43, 43, 44}, []int{6, 28, 50}},
}

// qrCode is a finished code: dark[y][x].
type qrCode struct {
	size int
	dark [][]bool
}

// qrEncode makes the QR code for data.
func qrEncode(data []byte) (*qrCode, error) {
	ver := 0
	for v := 1; v <= 10; v++ {
		capacity := 0
		for _, n := range qrVersions[v].blocks {
			capacity += n
		}
		countBits := 8
		if v >= 10 {
			countBits = 16
		}
		if 4+countBits+8*len(data) <= 8*capacity {
			ver = v
			break
		}
	}
	if ver == 0 {
		return nil, errors.New("too long for a QR code here")
	}
	q := newQR(ver)
	words := q.codewords(data)
	q.place(words)
	best, bestScore := 0, -1
	for m := 0; m < 8; m++ {
		q.mask(m)
		q.format(m)
		if s := q.penalty(); bestScore < 0 || s < bestScore {
			best, bestScore = m, s
		}
		q.mask(m) // undo
	}
	q.mask(best)
	q.format(best)
	return &qrCode{q.size, q.dark}, nil
}

type qrBuild struct {
	ver, size int
	dark, fn  [][]bool // fn: part of a fixed pattern, not data
}

func newQR(ver int) *qrBuild {
	size := 17 + 4*ver
	q := &qrBuild{ver: ver, size: size}
	q.dark, q.fn = make([][]bool, size), make([][]bool, size)
	for y := range q.dark {
		q.dark[y], q.fn[y] = make([]bool, size), make([]bool, size)
	}
	for i := 0; i < size; i++ { // timing patterns
		q.set(6, i, i%2 == 0)
		q.set(i, 6, i%2 == 0)
	}
	for _, c := range [][2]int{{3, 3}, {size - 4, 3}, {3, size - 4}} { // finders and their separators
		for dy := -4; dy <= 4; dy++ {
			for dx := -4; dx <= 4; dx++ {
				x, y := c[0]+dx, c[1]+dy
				if x >= 0 && x < size && y >= 0 && y < size {
					d := max(abs(dx), abs(dy))
					q.set(x, y, d != 2 && d != 4)
				}
			}
		}
	}
	al := qrVersions[ver].align
	for i, ay := range al { // alignment patterns, except where the finders are
		for j, ax := range al {
			if i == 0 && j == 0 || i == 0 && j == len(al)-1 || i == len(al)-1 && j == 0 {
				continue
			}
			for dy := -2; dy <= 2; dy++ {
				for dx := -2; dx <= 2; dx++ {
					q.set(ax+dx, ay+dy, max(abs(dx), abs(dy)) != 1)
				}
			}
		}
	}
	q.format(0) // reserves the format areas; written again once the mask is chosen
	if ver >= 7 {
		rem := ver
		for i := 0; i < 12; i++ {
			rem = rem<<1 ^ (rem>>11)*0x1F25
		}
		bits := ver<<12 | rem
		for i := 0; i < 18; i++ {
			on := bits>>i&1 == 1
			a, b := size-11+i%3, i/3
			q.set(a, b, on)
			q.set(b, a, on)
		}
	}
	return q
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func (q *qrBuild) set(x, y int, on bool) {
	q.dark[y][x] = on
	q.fn[y][x] = true
}

// formatBits is the 15-bit format word for level M and a mask.
func qrFormatBits(mask int) int {
	data := 0<<3 | mask // level M is 00
	rem := data
	for i := 0; i < 10; i++ {
		rem = rem<<1 ^ (rem>>9)*0x537
	}
	return (data<<10 | rem) ^ 0x5412
}

// format writes the format word in both places, and the dark module.
func (q *qrBuild) format(mask int) {
	bits, n := qrFormatBits(mask), q.size
	bit := func(i int) bool { return bits>>i&1 == 1 }
	for i := 0; i <= 5; i++ {
		q.set(8, i, bit(i))
	}
	q.set(8, 7, bit(6))
	q.set(8, 8, bit(7))
	q.set(7, 8, bit(8))
	for i := 9; i < 15; i++ {
		q.set(14-i, 8, bit(i))
	}
	for i := 0; i < 8; i++ {
		q.set(n-1-i, 8, bit(i))
	}
	for i := 8; i < 15; i++ {
		q.set(8, n-15+i, bit(i))
	}
	q.set(8, n-8, true)
}

// codewords: the data in byte mode, padded, then the blocks interleaved
// with their error correction.
func (q *qrBuild) codewords(data []byte) []byte {
	v := qrVersions[q.ver]
	capacity := 0
	for _, n := range v.blocks {
		capacity += n
	}
	var bits []bool
	put := func(val, n int) {
		for i := n - 1; i >= 0; i-- {
			bits = append(bits, val>>i&1 == 1)
		}
	}
	put(0b0100, 4)
	if q.ver >= 10 {
		put(len(data), 16)
	} else {
		put(len(data), 8)
	}
	for _, b := range data {
		put(int(b), 8)
	}
	put(0, min(4, 8*capacity-len(bits)))
	for len(bits)%8 != 0 {
		bits = append(bits, false)
	}
	all := make([]byte, 0, capacity)
	for i := 0; i < len(bits); i += 8 {
		var b byte
		for j := 0; j < 8; j++ {
			if bits[i+j] {
				b |= 1 << (7 - j)
			}
		}
		all = append(all, b)
	}
	for pad := byte(0xEC); len(all) < capacity; pad ^= 0xEC ^ 0x11 {
		all = append(all, pad)
	}
	div := rsDivisor(v.ec)
	var blocks, eccs [][]byte
	for _, n := range v.blocks {
		blocks = append(blocks, all[:n])
		eccs = append(eccs, rsRemainder(all[:n], div))
		all = all[n:]
	}
	var out []byte
	for i := 0; i < v.blocks[len(v.blocks)-1]; i++ {
		for _, b := range blocks {
			if i < len(b) {
				out = append(out, b[i])
			}
		}
	}
	for i := 0; i < v.ec; i++ {
		for _, e := range eccs {
			out = append(out, e[i])
		}
	}
	return out
}

// place puts the codewords in the zigzag order, two columns at a time from
// the bottom right, skipping the fixed patterns.
func (q *qrBuild) place(words []byte) {
	i, n := 0, q.size
	for right := n - 1; right >= 1; right -= 2 {
		if right == 6 {
			right = 5
		}
		for vert := 0; vert < n; vert++ {
			for j := 0; j < 2; j++ {
				x, y := right-j, vert
				if (right+1)&2 == 0 {
					y = n - 1 - vert
				}
				if !q.fn[y][x] && i < 8*len(words) {
					q.dark[y][x] = words[i>>3]>>(7-i&7)&1 == 1
					i++
				}
			}
		}
	}
}

// mask flips the data modules by one of the eight patterns (twice undoes it).
func (q *qrBuild) mask(m int) {
	for y := 0; y < q.size; y++ {
		for x := 0; x < q.size; x++ {
			if q.fn[y][x] {
				continue
			}
			var flip bool
			switch m {
			case 0:
				flip = (x+y)%2 == 0
			case 1:
				flip = y%2 == 0
			case 2:
				flip = x%3 == 0
			case 3:
				flip = (x+y)%3 == 0
			case 4:
				flip = (x/3+y/2)%2 == 0
			case 5:
				flip = x*y%2+x*y%3 == 0
			case 6:
				flip = (x*y%2+x*y%3)%2 == 0
			case 7:
				flip = ((x+y)%2+x*y%3)%2 == 0
			}
			if flip {
				q.dark[y][x] = !q.dark[y][x]
			}
		}
	}
}

// penalty scores how hard a masked code is to read (lower is better): long
// runs, 2x2 blocks, finder-like stripes and too much of one colour.
func (q *qrBuild) penalty() int {
	n, score := q.size, 0
	at := func(x, y int, col bool) bool {
		if col {
			return q.dark[x][y]
		}
		return q.dark[y][x]
	}
	finder := []bool{true, false, true, true, true, false, true}
	for _, col := range []bool{false, true} {
		for y := 0; y < n; y++ {
			run := 1
			for x := 1; x <= n; x++ {
				if x < n && at(x, y, col) == at(x-1, y, col) {
					run++
					continue
				}
				if run >= 5 {
					score += 3 + run - 5
				}
				run = 1
			}
			for x := 0; x+7 <= n; x++ {
				match := true
				for k, d := range finder {
					if at(x+k, y, col) != d {
						match = false
						break
					}
				}
				if !match {
					continue
				}
				light := func(from, to int) bool {
					for k := from; k < to; k++ {
						if k >= 0 && k < n && at(k, y, col) {
							return false
						}
					}
					return true
				}
				if light(x-4, x) || light(x+7, x+11) {
					score += 40
				}
			}
		}
	}
	darkN := 0
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			if q.dark[y][x] {
				darkN++
			}
			if x+1 < n && y+1 < n {
				c := q.dark[y][x]
				if q.dark[y][x+1] == c && q.dark[y+1][x] == c && q.dark[y+1][x+1] == c {
					score += 3
				}
			}
		}
	}
	total := n * n
	k := (abs(darkN*20-total*10) + total - 1) / total
	return score + max(0, k-1)*10
}

// Reed-Solomon over GF(256) with the polynomial 0x11D, as QR codes use.
func gfMul(x, y byte) byte {
	var z byte
	for i := 7; i >= 0; i-- {
		z = z<<1 ^ byte((int(z)>>7)*0x1D)
		z ^= byte((int(y)>>i)&1) * x
	}
	return z
}

func rsDivisor(degree int) []byte {
	out := make([]byte, degree)
	out[degree-1] = 1
	root := byte(1)
	for i := 0; i < degree; i++ {
		for j := range out {
			out[j] = gfMul(out[j], root)
			if j+1 < len(out) {
				out[j] ^= out[j+1]
			}
		}
		root = gfMul(root, 2)
	}
	return out
}

func rsRemainder(data, div []byte) []byte {
	out := make([]byte, len(div))
	for _, b := range data {
		f := b ^ out[0]
		copy(out, out[1:])
		out[len(out)-1] = 0
		for i := range out {
			out[i] ^= gfMul(div[i], f)
		}
	}
	return out
}

// svg draws the code with a light border four modules wide (always dark on
// light, so it scans in dark mode too). label is what it's read aloud as.
func (c *qrCode) svg(label string) string {
	var b strings.Builder
	n := c.size + 8
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" shape-rendering="crispEdges" role="img" aria-label="%s"><rect width="%d" height="%d" fill="#fff"/><path fill="#000" d="`, n, n, label, n, n)
	for y := 0; y < c.size; y++ {
		for x := 0; x < c.size; x++ {
			if c.dark[y][x] {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x+4, y+4)
			}
		}
	}
	b.WriteString(`"/></svg>`)
	return b.String()
}

// QRAPI is /api/qr?text=: an address or a payment link as a QR code.
func QRAPI(rw http.ResponseWriter, r *http.Request) {
	text := r.URL.Query().Get("text")
	what := "the address"
	if strings.HasPrefix(text, "http") && strings.Contains(text, "/#/pay?") { // (wallet/requests.go)
		what = "the payment link"
		if !basics.Only(text, func(c byte) bool { return c > ' ' && c < 0x7f }) {
			http.Error(rw, "Not a payment link.", http.StatusBadRequest)
			return
		}
	} else if text == "" || len(text) > 120 || !basics.Only(text, func(c byte) bool { return basics.IsDigit(c) || basics.IsLetter(c) }) {
		http.Error(rw, "Not an address.", http.StatusBadRequest)
		return
	}
	c, err := qrEncode([]byte(text))
	if err != nil {
		http.Error(rw, err.Error(), http.StatusBadRequest)
		return
	}
	door.WriteJSON(rw, map[string]string{"SVG": c.svg("QR code for " + what)})
}
