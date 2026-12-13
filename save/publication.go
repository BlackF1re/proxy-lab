package save

import (
	"fmt"
	"net/netip"
	"time"

	"github.com/BlackF1re/proxy-lab/check"
	"github.com/BlackF1re/proxy-lab/config"
	"github.com/BlackF1re/proxy-lab/save/method"
	"gopkg.in/yaml.v3"
)

// The preferred selection indexes the global proxy list in the same file.
// This keeps publication atomic and avoids encoding proxy credentials twice.
type publicationMeta struct {
	Version   int       `yaml:"version"`
	CheckedAt time.Time `yaml:"checked-at"`
	Preferred []int     `yaml:"preferred"`
}

func preferredIndices(results []check.Result) []int {
	indices := make([]int, 0)
	for i, result := range results {
		addr, err := netip.ParseAddr(result.IP)
		if err != nil || !addr.IsGlobalUnicast() || addr.IsPrivate() {
			continue
		}
		switch result.Country {
		case "EE", "FI", "LV", "LT", "SE", "NL", "CZ", "BE":
			indices = append(indices, i)
		}
	}
	return indices
}

func savePublication(allYAML []byte, results []check.Result) error {
	meta, err := yaml.Marshal(publicationMeta{
		Version:   1,
		CheckedAt: time.Now().UTC(),
		Preferred: preferredIndices(results),
	})
	if err != nil {
		return fmt.Errorf("сформировать метаданные подписки: %w", err)
	}
	publication := make([]byte, 0, len(meta)+len(allYAML))
	publication = append(publication, meta...)
	publication = append(publication, allYAML...)
	if err := method.SaveToLocal(publication, "publication.yaml"); err != nil {
		return fmt.Errorf("сохранить публикацию: %w", err)
	}
	if config.GlobalConfig.SaveMethod == "webdav" {
		if err := method.ValiWebDAVConfig(); err != nil {
			return err
		}
		if err := method.UploadToWebDAV(publication, "publication.yaml"); err != nil {
			return err
		}
	}
	return nil
}
