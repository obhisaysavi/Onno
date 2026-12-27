//go:build windows

package mountfs

func peakOSRSSBytes() (uint64, error) {
	_, peakWS, err := winProcessRSSBytes()
	return peakWS, err
}
