package security

import (
	"errors"
	"image"
	"math"

	xdraw "golang.org/x/image/draw"
)

type finderCenter struct {
	x     float64
	y     float64
	mSize float64
	hits  int
}

var ErrQRBudget = errors.New("二维码检测计算量过高")

// ScanQRCode accepts only an already-preflighted image.
func ScanQRCode(img image.Image) (bool, error) {
	return scanQRCode(img, 20_000_000)
}

type qrWork struct {
	remaining  int
	candidates int
}

func (b *qrWork) spend(n int) bool {
	if n > b.remaining {
		return false
	}
	b.remaining -= n
	return true
}

func ratio11311(r [5]int) (float64, bool) {
	total := r[0] + r[1] + r[2] + r[3] + r[4]
	if total < 7 {
		return 0, false
	}
	for i := 0; i < 5; i++ {
		if r[i] == 0 {
			return 0, false
		}
	}
	unit := float64(total) / 7.0
	tol := unit * 0.55
	if math.Abs(float64(r[0])-unit) < tol &&
		math.Abs(float64(r[1])-unit) < tol &&
		math.Abs(float64(r[2])-3.0*unit) < 3.0*tol &&
		math.Abs(float64(r[3])-unit) < tol &&
		math.Abs(float64(r[4])-unit) < tol {
		return unit, true
	}
	return 0, false
}

func crossCheckVertical(bin []bool, w, h, cx, startY, maxCount int, hUnit float64) (float64, float64, bool) {
	if cx < 0 || cx >= w || startY < 0 || startY >= h || !bin[startY*w+cx] {
		return 0, 0, false
	}
	var r [5]int

	// Center black run (r[2])
	y := startY
	for y >= 0 && bin[y*w+cx] {
		r[2]++
		y--
	}
	if y < 0 {
		return 0, 0, false
	}
	// Upper white run (r[1])
	for y >= 0 && !bin[y*w+cx] && r[1] <= maxCount {
		r[1]++
		y--
	}
	if y < 0 || r[1] > maxCount {
		return 0, 0, false
	}
	// Upper black run (r[0])
	for y >= 0 && bin[y*w+cx] && r[0] <= maxCount {
		r[0]++
		y--
	}
	if r[0] > maxCount {
		return 0, 0, false
	}

	// Downward from startY+1
	y = startY + 1
	for y < h && bin[y*w+cx] {
		r[2]++
		y++
	}
	if y >= h {
		return 0, 0, false
	}
	// Lower white run (r[3])
	for y < h && !bin[y*w+cx] && r[3] <= maxCount {
		r[3]++
		y++
	}
	if y >= h || r[3] > maxCount {
		return 0, 0, false
	}
	// Lower black run (r[4])
	for y < h && bin[y*w+cx] && r[4] <= maxCount {
		r[4]++
		y++
	}
	if r[4] > maxCount {
		return 0, 0, false
	}

	vUnit, ok := ratio11311(r)
	if !ok {
		return 0, 0, false
	}
	if math.Abs(vUnit-hUnit)/math.Max(vUnit, hUnit) > 0.4 {
		return 0, 0, false
	}
	total := r[0] + r[1] + r[2] + r[3] + r[4]
	centerY := float64(y) - float64(total)/2.0
	return centerY, (hUnit + vUnit) * 0.5, true
}

func crossCheckDiagonal(bin []bool, w, h, cx, cy, maxCount int, refUnit float64) bool {
	if cx < 0 || cx >= w || cy < 0 || cy >= h || !bin[cy*w+cx] {
		return false
	}
	var r [5]int
	d := 0
	for cy-d >= 0 && cx-d >= 0 && bin[(cy-d)*w+(cx-d)] {
		r[2]++
		d++
	}
	if cy-d < 0 || cx-d < 0 {
		return false
	}
	for cy-d >= 0 && cx-d >= 0 && !bin[(cy-d)*w+(cx-d)] && r[1] <= maxCount {
		r[1]++
		d++
	}
	if cy-d < 0 || cx-d < 0 || r[1] > maxCount {
		return false
	}
	for cy-d >= 0 && cx-d >= 0 && bin[(cy-d)*w+(cx-d)] && r[0] <= maxCount {
		r[0]++
		d++
	}
	if r[0] > maxCount {
		return false
	}

	d = 1
	for cy+d < h && cx+d < w && bin[(cy+d)*w+(cx+d)] {
		r[2]++
		d++
	}
	if cy+d >= h || cx+d >= w {
		return false
	}
	for cy+d < h && cx+d < w && !bin[(cy+d)*w+(cx+d)] && r[3] <= maxCount {
		r[3]++
		d++
	}
	if cy+d >= h || cx+d >= w || r[3] > maxCount {
		return false
	}
	for cy+d < h && cx+d < w && bin[(cy+d)*w+(cx+d)] && r[4] <= maxCount {
		r[4]++
		d++
	}
	if r[4] > maxCount {
		return false
	}

	dUnit, ok := ratio11311(r)
	if !ok {
		return false
	}
	// Diagonal across a square is ~1.414x module size, allow [0.65, 1.85]
	ratio := dUnit / refUnit
	return ratio >= 0.6 && ratio <= 1.9
}

func detectFinderTriad(bin []bool, w, h int, budget *qrWork) (bool, error) {
	const maxCenters = 96
	var centers []finderCenter

	mergeCandidate := func(cx, cy, unit float64) bool {
		rad := unit * 3.5
		for i := range centers {
			dx := centers[i].x - cx
			dy := centers[i].y - cy
			if dx*dx+dy*dy <= rad*rad && math.Abs(centers[i].mSize-unit)/math.Max(centers[i].mSize, unit) < 0.45 {
				n := float64(centers[i].hits)
				centers[i].x = (centers[i].x*n + cx) / (n + 1)
				centers[i].y = (centers[i].y*n + cy) / (n + 1)
				centers[i].mSize = (centers[i].mSize*n + unit) / (n + 1)
				centers[i].hits++
				return true
			}
		}
		if len(centers) == maxCenters {
			return false
		}
		centers = append(centers, finderCenter{x: cx, y: cy, mSize: unit, hits: 1})
		return true
	}
	checkCandidate := func(runs [5]int, x, y int) bool {
		hUnit, ok := ratio11311(runs)
		if !ok {
			return true
		}
		// Each cross-check can visit a full column/diagonal; reserve their
		// worst-case work plus the scan of existing centers before running.
		if budget.candidates == 0 || !budget.spend(2*h+maxCenters+16) {
			return false
		}
		budget.candidates--
		total := runs[0] + runs[1] + runs[2] + runs[3] + runs[4]
		cx := float64(x) - float64(total)/2.0
		maxCnt := runs[2]*2 + 4
		if cy, avgU, ok := crossCheckVertical(bin, w, h, int(cx), y, maxCnt, hUnit); ok {
			if crossCheckDiagonal(bin, w, h, int(cx), int(cy), maxCnt*2, avgU) {
				return mergeCandidate(cx, cy, avgU)
			}
		}
		return true
	}

	for y := 0; y < h; y++ {
		var runs [5]int
		state := 0
		rowOff := y * w
		for x := 0; x < w; x++ {
			isBlack := bin[rowOff+x]
			if isBlack {
				if state == 1 || state == 3 {
					state++
				}
				runs[state]++
			} else {
				if state == 0 || state == 2 {
					if runs[state] == 0 {
						continue // wait for leading black pixel
					}
					state++
					runs[state]++
				} else if state == 4 {
					if !checkCandidate(runs, x, y) {
						return false, ErrQRBudget
					}
					// Shift window by 2 runs
					runs[0] = runs[2]
					runs[1] = runs[3]
					runs[2] = runs[4]
					runs[3] = 1
					runs[4] = 0
					state = 3
				} else {
					runs[state]++
				}
			}
		}
		if state == 4 && !checkCandidate(runs, w, y) {
			return false, ErrQRBudget
		}
	}

	if len(centers) < 3 {
		return false, nil
	}

	// Verify ISO/IEC 18004 L-shaped right-angle isosceles triad among candidate finder centers
	n := len(centers)
	for i := 0; i < n; i++ {
		a := centers[i]
		for j := 0; j < n; j++ {
			if !budget.spend(1) {
				return false, ErrQRBudget
			}
			if j == i {
				continue
			}
			b := centers[j]
			if math.Abs(a.mSize-b.mSize)/math.Max(a.mSize, b.mSize) > 0.35 {
				continue
			}
			v1x, v1y := b.x-a.x, b.y-a.y
			d1 := math.Hypot(v1x, v1y)
			avgM12 := (a.mSize + b.mSize) * 0.5
			modSpan := d1 / avgM12
			if modSpan < 11.0 || modSpan > 185.0 {
				continue
			}
			for k := j + 1; k < n; k++ {
				if !budget.spend(1) {
					return false, ErrQRBudget
				}
				if k == i {
					continue
				}
				c := centers[k]
				if math.Abs(a.mSize-c.mSize)/math.Max(a.mSize, c.mSize) > 0.35 {
					continue
				}
				v2x, v2y := c.x-a.x, c.y-a.y
				d2 := math.Hypot(v2x, v2y)
				if math.Abs(d1-d2)/math.Max(d1, d2) > 0.24 {
					continue
				}
				cosAngle := math.Abs(v1x*v2x+v1y*v2y) / (d1 * d2)
				if cosAngle < 0.22 {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func buildAdaptiveBinary(img image.Image) (binNormal []bool, binInverted []bool, w int, h int) {
	b := img.Bounds()
	w, h = b.Dx(), b.Dy()
	lum := make([]uint8, w*h)
	integral := make([]int64, (w+1)*(h+1))

	for y := 0; y < h; y++ {
		var rowSum int64
		for x := 0; x < w; x++ {
			r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			yv := uint8((299*(r>>8) + 587*(g>>8) + 114*(bl>>8)) / 1000)
			lum[y*w+x] = yv
			rowSum += int64(yv)
			integral[(y+1)*(w+1)+(x+1)] = integral[y*(w+1)+(x+1)] + rowSum
		}
	}

	win := w / 16
	if h/16 < win {
		win = h / 16
	}
	if win < 12 {
		win = 12
	}
	if win > 48 {
		win = 48
	}

	binNormal = make([]bool, w*h)
	binInverted = make([]bool, w*h)
	for y := 0; y < h; y++ {
		y0 := y - win
		if y0 < 0 {
			y0 = 0
		}
		y1 := y + win + 1
		if y1 > h {
			y1 = h
		}
		for x := 0; x < w; x++ {
			x0 := x - win
			if x0 < 0 {
				x0 = 0
			}
			x1 := x + win + 1
			if x1 > w {
				x1 = w
			}
			area := int64((x1 - x0) * (y1 - y0))
			sum := integral[y1*(w+1)+x1] - integral[y0*(w+1)+x1] - integral[y1*(w+1)+x0] + integral[y0*(w+1)+x0]
			pv := int64(lum[y*w+x]) * 100
			mean := sum * 100 / area
			binNormal[y*w+x] = pv < mean*88/100
			binInverted[y*w+x] = pv > mean*112/100
		}
	}
	return binNormal, binInverted, w, h
}

func scanQRCode(img image.Image, work int) (bool, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 21 || h < 21 {
		return false, nil
	}

	scanTarget := img
	budget := qrWork{remaining: work, candidates: 16_000}
	// Bound resize and the number of pixels visited by the binary scans.
	if w > 1600 || h > 1600 {
		nw, nh := 1600, h*1600/w
		if h > w {
			nh = 1600
			nw = w * 1600 / h
		}
		if nw < 1 {
			nw = 1
		}
		if nh < 1 {
			nh = 1
		}
		if !budget.spend(nw * nh) {
			return false, ErrQRBudget
		}
		dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
		xdraw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, b, xdraw.Src, nil)
		scanTarget = dst
	}

	if !budget.spend(4 * scanTarget.Bounds().Dx() * scanTarget.Bounds().Dy()) {
		return false, ErrQRBudget
	}
	norm, inv, sw, sh := buildAdaptiveBinary(scanTarget)
	found, err := detectFinderTriad(norm, sw, sh, &budget)
	if found || err != nil {
		return found, err
	}
	return detectFinderTriad(inv, sw, sh, &budget)
}
