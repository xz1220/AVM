//go:build !unix

package prefstore

import "os"

func lockPreferenceFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

func unlockPreferenceFile(f *os.File) error {
	if f == nil {
		return nil
	}
	return f.Close()
}
