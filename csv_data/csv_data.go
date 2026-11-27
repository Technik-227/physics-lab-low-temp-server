// Package csvdata embeds the reference data files that live next to this file
// in the repo's csv_data/ folder. go:embed can only see files inside its own
// package directory (no "..", no absolute paths), which is why the embed
// lives here and not in simulator/.
package csvdata

import _ "embed"

// YBCOResistivityCurves is csv_data/ybco_resistivity_curves.csv. If the file
// is missing or renamed, the build fails (it does not fail at runtime).
//
//go:embed ybco_resistivity_curves.csv
var YBCOResistivityCurves []byte
