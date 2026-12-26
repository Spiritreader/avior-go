package comparator

import (
	"testing"

	"github.com/Spiritreader/avior-go/config"
	"github.com/Spiritreader/avior-go/consts"
	"github.com/Spiritreader/avior-go/media"
)

func TestAudioModuleHighAccuracyComparesStereoAndMultiSymmetrically(t *testing.T) {
	module := &AudioModule{}
	module.Init(config.ModuleConfig{
		Enabled:  true,
		Settings: map[string]interface{}{"Accuracy": consts.AUDIO_ACC_HIGH},
	})

	_, result, _ := module.Run(
		media.File{AudioFormat: media.MULTI},
		media.File{AudioFormat: media.STEREO},
	)
	if result != REPL {
		t.Fatalf("higher-quality multichannel result = %q, want %q", result, REPL)
	}

	_, result, _ = module.Run(
		media.File{AudioFormat: media.STEREO},
		media.File{AudioFormat: media.MULTI},
	)
	if result != DISC {
		t.Fatalf("lower-quality stereo result = %q, want %q", result, DISC)
	}
}
