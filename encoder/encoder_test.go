package encoder

import (
	"testing"

	"github.com/Spiritreader/avior-go/config"
	"github.com/Spiritreader/avior-go/media"
)

func TestParseOutParsesPositionWithFraction(t *testing.T) {
	state.Clear()
	defer state.Clear()

	parseOut("frame=  272 fps=271 q=15.0 size=     512kB time=00:00:11.07 bitrate= 378.8kbits/s dup=0 drop=269 speed=  11x", true)
	if got := state.Encoder.Position.Format("15:04:05"); got != "00:00:11" {
		t.Fatalf("encoder position = %q, want 00:00:11", got)
	}
}

func TestEncode(t *testing.T) {
	config.LoadLocalFrom("../config.json")
	testFile := media.File{Path: `\\UMS\recording_pool\Manual\Thomas Hengelbrock dirigiert Ravel und Franck.mkv`}
	testFile.Update()
	dst := "D:\\Recording\\testencode"
	Encode(testFile, 0, 0, false, &dst)
}
