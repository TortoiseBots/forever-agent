package objects

// The spline a boat's or zeppelin's path leg is built on, a port of Movement::Spline<double> as TransportMgr.cpp
// configures it (SplineRawInitializer, TransportMgr.cpp:344-360; Spline.h/Spline.cpp/SplineImpl.h at core commit
// 909a69a07d). The initializer keeps the raw TaxiPathNode points with no virtual endpoints, so index_lo is 1 and
// index_hi is count-2: the spline starts at the second point and ends at the second-to-last, and the last point is
// only a Catmull-Rom tangent. Segment lengths are the same 20-sample chord sums, in float, accumulated in double;
// evaluation is the same row-vector Catmull-Rom matrix in float.

import "math"

// pathVec is a G3D::Vector3: three 32-bit floats.
type pathVec struct {
	x, y, z float32
}

func (a pathVec) sub(b pathVec) pathVec {
	return pathVec{a.x - b.x, a.y - b.y, a.z - b.z}
}

// length is G3D's Vector3::length: the square root of the float dot product.
func (a pathVec) length() float32 {
	return float32(math.Sqrt(float64(a.x*a.x + a.y*a.y + a.z*a.z)))
}

// transportSpline is Movement::Spline<double> after init_spline_custom(SplineRawInitializer) and initLengths.
type transportSpline struct {
	points  []pathVec
	lo, hi  int
	steps   int
	lengths []float64
}

const transportSplineSteps = 20 // TransportMgr.cpp's set_steps_per_segment(20)

// newTransportSpline builds the spline over points, nil when there is no segment to walk: the raw initializer's
// lo=1/hi=count-2 needs at least four points for one segment.
func newTransportSpline(points []pathVec) *transportSpline {
	if len(points) < 4 {
		return nil
	}
	s := &transportSpline{points: points, lo: 1, hi: len(points) - 2, steps: transportSplineSteps}
	s.initLengths()
	return s
}

// initLengths is Spline::initLengths: lengths[i] is the distance from the spline's start to point i, each segment
// length a float.
func (s *transportSpline) initLengths() {
	s.lengths = make([]float64, s.hi+1)
	i := s.lo
	var length float64
	for i < s.hi {
		length += float64(s.segLength(i))
		i++
		s.lengths[i] = length
	}
}

// length is Spline::length.
func (s *transportSpline) length() float64 {
	return s.lengths[s.hi]
}

// lengthAt is Spline::length(index): the distance from the spline's start to point index.
func (s *transportSpline) lengthAt(index int) float64 {
	if index < 0 || index >= len(s.lengths) {
		return 0
	}
	return s.lengths[index]
}

// evaluate is SplineBase::EvaluateCatmullRom at segment index and parameter t in [0, 1].
func (s *transportSpline) evaluate(index int, t float32) pathVec {
	t2 := t * t
	t3 := t2 * t
	// The rows of the s_catmullRomCoeffs matrix: weights = (t^3, t^2, t, 1) * matrix.
	w0 := -0.5*t3 + t2 - 0.5*t
	w1 := 1.5*t3 - 2.5*t2 + 1
	w2 := -1.5*t3 + 2*t2 + 0.5*t
	w3 := 0.5*t3 - 0.5*t2
	p0, p1, p2, p3 := s.points[index-1], s.points[index], s.points[index+1], s.points[index+2]
	return pathVec{
		p0.x*w0 + p1.x*w1 + p2.x*w2 + p3.x*w3,
		p0.y*w0 + p1.y*w1 + p2.y*w2 + p3.y*w3,
		p0.z*w0 + p1.z*w1 + p2.z*w2 + p3.z*w3,
	}
}

// derivative is SplineBase::EvaluateDerivativeCatmullRom: the Catmull-Rom tangent at segment index and t.
func (s *transportSpline) derivative(index int, t float32) pathVec {
	t2 := t * t
	w0 := -1.5*t2 + 2*t - 0.5
	w1 := 4.5*t2 - 5*t
	w2 := -4.5*t2 + 4*t + 0.5
	w3 := 1.5*t2 - t
	p0, p1, p2, p3 := s.points[index-1], s.points[index], s.points[index+1], s.points[index+2]
	return pathVec{
		p0.x*w0 + p1.x*w1 + p2.x*w2 + p3.x*w3,
		p0.y*w0 + p1.y*w1 + p2.y*w2 + p3.y*w3,
		p0.z*w0 + p1.z*w1 + p2.z*w2 + p3.z*w3,
	}
}

// segLength is SplineBase::SegLengthCatmullRom: the sum of steps chord lengths from points[index] to
// points[index+1].
func (s *transportSpline) segLength(index int) float32 {
	cur := s.points[index]
	var total float32
	for k := 1; k <= s.steps; k++ {
		next := s.evaluate(index, float32(k)/float32(s.steps))
		total += next.sub(cur).length()
		cur = next
	}
	return total
}

// computeIndex is Spline::computeIndex: the segment at fraction t of the spline's length, and the segment's
// parameter. t is a float, as the C++ passes it (std::fmin's double result converts to computeIndex's float).
func (s *transportSpline) computeIndex(t float32) (index int, u float32) {
	length := float64(t) * s.length()
	i := s.lo
	for i+1 < s.hi && s.lengths[i+1] < length {
		i++
	}
	// The C++ divides by (float)(lengths[i+1]-lengths[i]); a zero-length segment gives an infinite parameter, as
	// there too.
	segment := float32(s.lengths[i+1] - s.lengths[i])
	return i, float32((length - s.lengths[i]) / float64(segment))
}
