//go:build windows

package keys

// Windows cannot sync an open directory handle, so the directory sync is skipped. The replacement is
// still a single os.Rename, which Go does not guarantee to be atomic on Windows.
func openDirectoryForSync(_ string) (syncDirectory, error) {
	return noDirectorySync{}, nil
}

type noDirectorySync struct{}

func (noDirectorySync) Sync() error  { return nil }
func (noDirectorySync) Close() error { return nil }
