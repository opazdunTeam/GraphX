//go:build !windows

package objectstore

import "os"

func openArtifactSpool() (*os.File, error) {
	file, err := os.CreateTemp("", "graphx-artifact-*")
	if err != nil {
		return nil, err
	}
	if err := os.Remove(file.Name()); err != nil {
		_ = file.Close()
		_ = os.Remove(file.Name())
		return nil, err
	}
	return file, nil
}
