package platform

import (
	"fmt"
	"math"
	"strings"
)

// 图形卡片的柔和图形：折线改为平滑曲线，环形图的扇形带圆角。两者都只改变外观，不改变数值的位置与占比。

// curvePoint 是折线在一个类目上的点；ok 为假表示没有数据，曲线在此断开。
type curvePoint struct {
	y  float64
	ok bool
}

// smoothCurve 是一条平滑折线，slopes 为各点处的切线斜率（相邻类目的间距为 1）。
type smoothCurve struct {
	points []curvePoint
	slopes []float64
}

// newSmoothCurve 用单调三次插值计算各点的斜率：曲线经过每个数据点，相邻两点之间只升或只降，
// 不会画出数据中没有的高峰或低谷，也不会越过零线。
func newSmoothCurve(points []curvePoint) smoothCurve {
	slopes := make([]float64, len(points))
	at := func(i int) bool { return i >= 0 && i < len(points) && points[i].ok }
	inner := func(i int) float64 {
		before, after := points[i].y-points[i-1].y, points[i+1].y-points[i].y
		// 高峰、低谷与持平处的切线水平。
		if before*after <= 0 {
			return 0
		}
		return math.Copysign(min(math.Abs(before), math.Abs(after), math.Abs(before+after)/4)*2, before)
	}
	for i := range points {
		if at(i) && at(i-1) && at(i+1) {
			slopes[i] = inner(i)
		}
	}
	// 每段连续数据的首末两点只有一侧有相邻点，按相邻点的斜率推算；只有两点时为直线。
	for i := range points {
		switch {
		case !at(i) || at(i-1) == at(i+1):
		case at(i + 1):
			slopes[i] = endSlope(points[i+1].y-points[i].y, slopes[i+1], at(i+2))
		default:
			slopes[i] = endSlope(points[i].y-points[i-1].y, slopes[i-1], at(i-2))
		}
	}
	return smoothCurve{points, slopes}
}

// endSlope 是端点的斜率：step 为端点与相邻点的高差，next 为相邻点的斜率，inner 表示相邻点另一侧还有数据。
func endSlope(step, next float64, inner bool) float64 {
	if !inner {
		return step
	}
	return (3*step - next) / 2
}

// height 返回从第 x 点向第 next 点（相邻类目）走过 t（0 到 1）处的曲线高度，用于让数值标签避开曲线。
func (c smoothCurve) height(x, next int, t float64) float64 {
	direction := float64(next - x)
	u := 1 - t
	return c.points[x].y*u*u*(1+2*t) + c.points[next].y*t*t*(3-2*t) +
		direction*(c.slopes[x]*t*u*u-c.slopes[next]*t*t*u)
}

// path 返回曲线的 SVG 路径：横向每个类目宽 1，纵向为距顶部的百分比；缺失值处断开。
func (c smoothCurve) path() string {
	var out strings.Builder
	for x, p := range c.points {
		if !p.ok {
			continue
		}
		center := float64(x) + .5
		if x == 0 || !c.points[x-1].ok {
			fmt.Fprintf(&out, "M%.1f %.2f", center, 100-p.y)
			continue
		}
		before := c.points[x-1]
		fmt.Fprintf(&out, "C%.3f %.2f %.3f %.2f %.1f %.2f", center-2./3, 100-before.y-c.slopes[x-1]/3,
			center-1./3, 100-p.y+c.slopes[x]/3, center, 100-p.y)
	}
	return out.String()
}

const (
	// ringOuter、ringInner 是环形图的外、内半径，ringCorner 是扇形圆角的最大半径；画布为 100 × 100。
	ringOuter  = 48.0
	ringInner  = 32.0
	ringCorner = 5.0
)

// ringSlice 返回环形图中一个圆角扇形的 SVG 路径。from 与 to 是占整圈的比例，从右侧起按顺时针方向计。
// 圆角只在扇形内侧收窄，不越过两边；扇形太窄时圆角随之减小。
func ringSlice(from, to float64) string {
	start, end := from*2*math.Pi, to*2*math.Pi
	// 内侧圆角的圆心到两边的距离等于圆角半径，由此得出该角度容得下的最大圆角。
	corner := ringCorner
	if half := (end - start) / 2; half < math.Pi/2 {
		corner = min(corner, ringInner*math.Sin(half)/(1-math.Sin(half)))
	}
	outer, inner := math.Asin(corner/(ringOuter-corner)), math.Asin(corner/(ringInner+corner))
	outerSide, innerSide := (ringOuter-corner)*math.Cos(outer), (ringInner+corner)*math.Cos(inner)
	at := func(radius, angle float64) string {
		return fmt.Sprintf("%.3f %.3f", 50+radius*math.Cos(angle), 50+radius*math.Sin(angle))
	}
	large := func(angle float64) int {
		if angle > math.Pi {
			return 1
		}
		return 0
	}
	var out strings.Builder
	round := func(point string) { fmt.Fprintf(&out, "A%.3f %.3f 0 0 1 %s", corner, corner, point) }
	fmt.Fprintf(&out, "M%s", at(outerSide, start))
	round(at(ringOuter, start+outer))
	fmt.Fprintf(&out, "A%g %g 0 %d 1 %s", ringOuter, ringOuter, large(end-start-2*outer), at(ringOuter, end-outer))
	round(at(outerSide, end))
	fmt.Fprintf(&out, "L%s", at(innerSide, end))
	round(at(ringInner, end-inner))
	fmt.Fprintf(&out, "A%g %g 0 %d 0 %s", ringInner, ringInner, large(end-start-2*inner), at(ringInner, start+inner))
	round(at(innerSide, start))
	out.WriteString("Z")
	return out.String()
}
