package dashboard

import "testing"

// TestMapDraw: the map's own decisions, run under node — which art a style and a zoom draw, the frame that holds both
// continents on one canvas, where a zone's name goes and when it has to be dropped, and which zone holds a world point.
func TestMapDraw(t *testing.T) { runCheck(t, "mapdraw_check.js", "mapdraw.js") }
