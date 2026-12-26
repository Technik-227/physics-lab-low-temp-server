package wire

const (
	Subprotocol  = "physlab.v2"
	HeaderFormat = "X-Wire-Format"

	FormatBinary = "physlab-bin-2"
	FormatJSON   = "json-1"
	FormatSeries = "series-hash-1"

	MediaBinary = "application/vnd.physlab.v2+binary"
	MediaSeries = "text/vnd.physlab.series-hash"
)
