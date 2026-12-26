package media

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// LibraryMetadata carries fields extracted by movie_nfo_lib from a recording's
// .txt/.log sidecars. It contains no Go-side parsing rules.
type LibraryMetadata struct {
	Title       string `json:"title"`
	Info        string `json:"info"`
	Description string `json:"description"`
}

// MetadataFromLibrary extracts sidecar metadata through the adapter that calls
// movie_metadata.metadata.extract_txt_metadata.
func MetadataFromLibrary(path string) (LibraryMetadata, error) {
	script := filepath.Join("/opt/avior-go-llm-compare", "extract_log.py")
	if adapter := os.Getenv("AVIOR_LLM_ADAPTER"); adapter != "" {
		script = filepath.Join(filepath.Dir(adapter), "extract_log.py")
	}
	basePath := strings.TrimSuffix(path, filepath.Ext(path))
	request, err := json.Marshal(map[string]string{"base_path": basePath})
	if err != nil {
		return LibraryMetadata{}, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "python3", script)
	cmd.Stdin = strings.NewReader(string(request) + "\n")
	output, err := cmd.Output()
	if err != nil {
		reason := err.Error()
		if exitErr, ok := err.(*exec.ExitError); ok && len(exitErr.Stderr) > 0 {
			reason += ": " + strings.TrimSpace(string(exitErr.Stderr))
		}
		return LibraryMetadata{}, fmt.Errorf("log metadata adapter failed: %s", reason)
	}
	return parseLibraryMetadata(output)
}

func parseLibraryMetadata(output []byte) (LibraryMetadata, error) {
	var metadata LibraryMetadata
	if err := json.Unmarshal(output, &metadata); err != nil {
		return LibraryMetadata{}, fmt.Errorf("invalid log metadata adapter response: %w", err)
	}
	return metadata, nil
}
