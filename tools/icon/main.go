// 生成程序图标：蓝底，上下两个反向箭头。用法：go run ./tools/icon 输出.png
package main

import (
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

func inside(x, y float64) (bool, bool) {
	dx, dy := math.Max(math.Abs(x-.5)-.22, 0), math.Max(math.Abs(y-.5)-.22, 0)
	bg := math.Hypot(dx, dy) < .19
	arrow := func(x, y float64) bool {
		return (x > .27 && x < .58 && math.Abs(y-.385) < .04) ||
			(x >= .56 && x < .73 && math.Abs(y-.385) < (.73-x)*.68)
	}
	return bg, arrow(x, y) || arrow(1-x, 1-y)
}

func main() {
	const n, k = 1024, 4
	m := image.NewNRGBA(image.Rect(0, 0, n, n))
	for y := 0; y < n; y++ {
		for x := 0; x < n; x++ {
			b, a := 0, 0
			for i := 0; i < k*k; i++ {
				p, q := inside((float64(x)+(float64(i%k)+.5)/k)/n, (float64(y)+(float64(i/k)+.5)/k)/n)
				if p {
					b++
				}
				if q {
					a++
				}
			}
			mix := func(c float64) uint8 { t := float64(a) / (k * k); return uint8(c*(1-t) + 255*t) }
			m.SetNRGBA(x, y, color.NRGBA{mix(31), mix(95), mix(208), uint8(b * 255 / (k * k))})
		}
	}
	f, err := os.Create(os.Args[1])
	if err != nil {
		panic(err)
	}
	if err := png.Encode(f, m); err != nil {
		panic(err)
	}
	f.Close()
}
