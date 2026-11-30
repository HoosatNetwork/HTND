package keys

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/HoosatNetwork/HTND/v2/domain/dagconfig"
)

func newTestFile(t *testing.T, path string, minSignatures uint32) *File {
	t.Helper()
	return &File{
		Version:            LastVersion,
		NumThreads:         defaultNumThreads,
		EncryptedMnemonics: []*EncryptedMnemonic{{cipher: []byte{1, 2, 3}, salt: []byte{4, 5, 6}}},
		ExtendedPublicKeys: []string{"xpub-test"},
		MinimumSignatures:  minSignatures,
		path:               path,
	}
}

// TestSaveRoundTrips pins the ordinary case: what Save writes, ReadKeysFile reads back identically.
func TestSaveRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	file := newTestFile(t, path, 1)

	if err := file.Save(); err != nil {
		t.Fatalf("Save: %+v", err)
	}

	read, err := ReadKeysFile(&dagconfig.MainnetParams, path)
	if err != nil {
		t.Fatalf("ReadKeysFile: %+v", err)
	}
	if read.MinimumSignatures != 1 || len(read.ExtendedPublicKeys) != 1 || read.ExtendedPublicKeys[0] != "xpub-test" {
		t.Fatalf("round-tripped file does not match what was saved: %+v", read)
	}
}

// TestSaveLeavesNoTempFileBehind pins that a successful Save cleans up after itself: only the real
// path exists afterward, no leftover ".tmp-*" file from the atomic-write staging step.
func TestSaveLeavesNoTempFileBehind(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	file := newTestFile(t, path, 1)

	if err := file.Save(); err != nil {
		t.Fatalf("Save: %+v", err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %+v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "keys.json" {
		t.Fatalf("expected exactly [keys.json] in %s, got %v", dir, entries)
	}
}

// TestSaveOverwritingALongerFileLeavesNoTrailingBytes is HTN-153's regression test.
//
// Save used to open with O_WRONLY|O_CREATE (no O_TRUNC) and encode directly over the existing file's
// bytes. Encoding shorter content than what was already there left the old file's tail in place after
// the new JSON value - here reproduced by seeding the path with a long pre-existing file before Save
// writes much shorter content. The write-to-temp-then-rename approach can't have this failure mode:
// the destination is always a brand new file.
func TestSaveOverwritingALongerFileLeavesNoTrailingBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	longPadding := make([]byte, 4096)
	for i := range longPadding {
		longPadding[i] = ' '
	}
	if err := os.WriteFile(path, append([]byte(`{"padding":"`), append(longPadding, []byte(`"}`)...)...), 0o600); err != nil {
		t.Fatalf("seed WriteFile: %+v", err)
	}

	file := newTestFile(t, path, 1)
	if err := file.Save(); err != nil {
		t.Fatalf("Save: %+v", err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %+v", err)
	}
	if len(raw) > 4096 {
		t.Fatalf("saved file is %d bytes, suspiciously close to or larger than the seeded padding - "+
			"the old file's tail was not replaced", len(raw))
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("saved file is not valid standalone JSON (a leftover tail would still parse with "+
			"json.Decoder.Decode, which stops at the first value, but not with json.Unmarshal): %s", err)
	}
}

// TestAFailedSaveLeavesTheExistingKeysFileIntact is the crash-safety property HTN-153 exists for,
// and the one that actually protects funds: a save that does not complete must leave the previous
// keys file exactly as it was.
//
// The pre-HTN-153 Save encoded straight over the live file, so an interruption anywhere in the
// write - a crash, a full disk, a killed process - left the seed file truncated or half-rewritten,
// with no copy of the original anywhere. Writing to a temp file and renaming means the destination
// is only ever replaced by a complete file, in one atomic step.
//
// The failure is injected by making the directory unwritable, so os.CreateTemp fails. That is the
// earliest point Save can fail: even a save that got nowhere must not have touched the original.
// TestASaveFailingAtTheRenameLeavesTheExistingKeysFileIntact covers the latest point.
func TestAFailedSaveLeavesTheExistingKeysFileIntact(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Chmod on a Windows directory only sets its read-only attribute, which does not stop files
		// being created in it, so there is no failure to inject this way.
		t.Skip("directory permissions do not prevent creating files on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root: directory permissions would not prevent the write")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	before := seedKeysFile(t, path)

	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("making the directory read-only: %+v", err)
	}
	// Restore permissions no matter how this test exits, or t.TempDir's cleanup fails too.
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	replacement := newTestFile(t, path, 2)
	if err := replacement.Save(); err == nil {
		t.Fatal("Save reported success although the directory is not writable")
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatalf("restoring directory permissions: %+v", err)
	}

	requireKeysFileUnchanged(t, path, before)
}

// TestASaveFailingAtTheRenameLeavesTheExistingKeysFileIntact fails Save at its last step, the rename
// into place, after the replacement has been written out and synced in full. Nothing short of the
// rename may touch the original, and the finished temp file must not be left behind either. Unlike
// the directory-permissions test above, this injection works on every platform.
func TestASaveFailingAtTheRenameLeavesTheExistingKeysFileIntact(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")
	before := seedKeysFile(t, path)

	injected := errors.New("injected rename failure")
	renameFile = func(string, string) error { return injected }
	t.Cleanup(func() { renameFile = os.Rename })

	replacement := newTestFile(t, path, 2)
	if err := replacement.Save(); !errors.Is(err, injected) {
		t.Fatalf("Save returned %v, want the injected rename failure", err)
	}

	requireKeysFileUnchanged(t, path, before)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %+v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "keys.json" {
		t.Fatalf("a failed save left files behind: expected exactly [keys.json] in %s, got %v", dir, entries)
	}
}

func TestLastUsedIndexCanBeRetriedAfterRenameFailure(t *testing.T) {
	for _, chain := range []struct {
		name string
		set  func(*File, uint32) error
		get  func(*File) uint32
	}{
		{"external", (*File).SetLastUsedExternalIndex, (*File).LastUsedExternalIndex},
		{"internal", (*File).SetLastUsedInternalIndex, (*File).LastUsedInternalIndex},
	} {
		t.Run(chain.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "keys.json")
			file := newTestFile(t, path, 1)
			const recorded = 1 << 31
			if err := chain.set(file, recorded); err != nil {
				t.Fatalf("seed counter: %v", err)
			}
			checkCounter := func(want uint32) {
				t.Helper()
				saved, err := ReadKeysFile(&dagconfig.MainnetParams, path)
				if err != nil {
					t.Fatalf("ReadKeysFile: %v", err)
				}
				if memory, disk := chain.get(file), chain.get(saved); memory != want || disk != want {
					t.Errorf("counter in memory = %d, on disk = %d, want %d in both", memory, disk, want)
				}
			}

			injected := errors.New("injected rename failure")
			originalRename := renameFile
			renameFile = func(string, string) error { return injected }
			t.Cleanup(func() { renameFile = originalRename })
			if err := chain.set(file, 1); !errors.Is(err, injected) {
				t.Fatalf("setting counter returned %v, want the injected rename failure", err)
			}
			checkCounter(recorded)

			renameFile = originalRename
			if err := chain.set(file, 1); err != nil {
				t.Fatalf("retrying counter: %v", err)
			}
			checkCounter(1)
		})
	}
}

func TestLastUsedIndexKeepsRenamedValueAfterDirectorySyncFailure(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("saving does not sync the directory on Windows")
	}
	dir := filepath.Join(t.TempDir(), "wallet")
	path := filepath.Join(dir, "keys.json")
	file := newTestFile(t, path, 1)
	if err := file.SetLastUsedExternalIndex(1 << 31); err != nil {
		t.Fatalf("seed counter: %v", err)
	}

	injected := errors.New("injected directory sync failure")
	openSyncDir = func(dir string) (syncDirectory, error) {
		directory, err := openDirectoryForSync(dir)
		if err != nil {
			return nil, err
		}
		return failingDirectorySync{directory, injected}, nil
	}
	t.Cleanup(func() { openSyncDir = openDirectoryForSync })
	if err := file.SetLastUsedExternalIndex(1); !errors.Is(err, injected) {
		t.Fatalf("setting counter returned %v, want a directory sync error", err)
	}
	saved, err := ReadKeysFile(&dagconfig.MainnetParams, path)
	if err != nil {
		t.Fatalf("ReadKeysFile: %v", err)
	}
	if memory, disk := file.LastUsedExternalIndex(), saved.LastUsedExternalIndex(); memory != 1 || disk != 1 {
		t.Errorf("counter in memory = %d, on disk = %d, want 1 in both", memory, disk)
	}
}

func TestInternalIndexSaveCanRetryAfterRenameFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	before := seedKeysFile(t, path)
	file, err := ReadKeysFile(&dagconfig.MainnetParams, path)
	if err != nil {
		t.Fatal(err)
	}

	injected := errors.New("injected rename failure")
	renameFile = func(string, string) error { return injected }
	t.Cleanup(func() { renameFile = os.Rename })
	if err := file.SetLastUsedInternalIndex(1); !errors.Is(err, injected) {
		t.Fatalf("setting the index returned %v, want the injected error", err)
	}
	if got := file.LastUsedInternalIndex(); got != 0 {
		t.Errorf("failed save left the internal index at %d, want 0", got)
	}
	requireKeysFileUnchanged(t, path, before)

	renameFile = os.Rename
	if err := file.SetLastUsedInternalIndex(1); err != nil {
		t.Fatal(err)
	}
	reloaded, err := ReadKeysFile(&dagconfig.MainnetParams, path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.LastUsedInternalIndex(); got != 1 {
		t.Errorf("retry persisted internal index %d, want 1", got)
	}
}

type failingDirectorySync struct {
	syncDirectory
	err error
}

func (d failingDirectorySync) Sync() error { return d.err }

func TestExternalReservationRetriesAfterDirectorySyncFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	seedKeysFile(t, path)
	params := &dagconfig.MainnetParams
	file, err := ReadKeysFile(params, path)
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected directory sync failure")
	openSyncDir = func(dir string) (syncDirectory, error) {
		directory, err := openDirectoryForSync(dir)
		if err != nil {
			return nil, err
		}
		return failingDirectorySync{directory, injected}, nil
	}
	t.Cleanup(func() { openSyncDir = openDirectoryForSync })

	// Each failed reservation must leave the index unrecorded, so the next one saves again.
	for range 2 {
		if err := file.ReserveExternalIndex(1); !errors.Is(err, injected) {
			t.Fatalf("reservation returned %v, want the directory sync error", err)
		}
		if got := file.LastUsedExternalIndex(); got != 0 {
			t.Fatalf("a failed reservation kept index %d in memory, so a retry would not save it", got)
		}
	}
	syncs := 0
	openSyncDir = func(dir string) (syncDirectory, error) {
		directory, err := openDirectoryForSync(dir)
		if err != nil {
			return nil, err
		}
		return countingDirectorySync{directory, &syncs}, nil
	}
	if err := file.ReserveExternalIndex(1); err != nil {
		t.Fatal(err)
	}
	if syncs != 1 {
		t.Fatalf("the successful retry synced the directory %d times, want 1", syncs)
	}
	reloaded, err := ReadKeysFile(params, path)
	if err != nil {
		t.Fatal(err)
	}
	if memory, disk := file.LastUsedExternalIndex(), reloaded.LastUsedExternalIndex(); memory != 1 || disk != 1 {
		t.Errorf("retry reserved index %d in memory and %d on disk, want index 1", memory, disk)
	}
}

type countingDirectorySync struct {
	syncDirectory
	syncs *int
}

func (d countingDirectorySync) Sync() error {
	err := d.syncDirectory.Sync()
	if err == nil {
		*d.syncs++
	}
	return err
}

func TestSyncDirectoryReportsAndCompletesTheSync(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	seedKeysFile(t, path)
	file, err := ReadKeysFile(&dagconfig.MainnetParams, path)
	if err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected directory sync failure")
	openSyncDir = func(dir string) (syncDirectory, error) {
		directory, err := openDirectoryForSync(dir)
		if err != nil {
			return nil, err
		}
		return failingDirectorySync{directory, injected}, nil
	}
	t.Cleanup(func() { openSyncDir = openDirectoryForSync })
	if err := file.SyncDirectory(); !errors.Is(err, injected) {
		t.Fatalf("SyncDirectory returned %v, want the directory sync error", err)
	}
	syncs := 0
	openSyncDir = func(dir string) (syncDirectory, error) {
		if dir != filepath.Dir(path) {
			t.Errorf("synced %s, want the keys file's directory", dir)
		}
		directory, err := openDirectoryForSync(dir)
		if err != nil {
			return nil, err
		}
		return countingDirectorySync{directory, &syncs}, nil
	}
	if err := file.SyncDirectory(); err != nil || syncs != 1 {
		t.Fatalf("SyncDirectory: %v after %d syncs, want one sync", err, syncs)
	}
}

func TestInternalReservationRetriesAfterDirectorySyncFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "keys.json")
	seedKeysFile(t, path)
	params := &dagconfig.MainnetParams
	file, err := ReadKeysFile(params, path)
	if err != nil {
		t.Fatal(err)
	}

	injected := errors.New("injected directory sync failure")
	openSyncDir = func(dir string) (syncDirectory, error) {
		directory, err := openDirectoryForSync(dir)
		if err != nil {
			return nil, err
		}
		return failingDirectorySync{directory, injected}, nil
	}
	t.Cleanup(func() { openSyncDir = openDirectoryForSync })

	for range 2 {
		if err := file.ReserveInternalIndex(file.LastUsedInternalIndex() + 1); !errors.Is(err, injected) {
			t.Fatalf("reservation returned %v, want the directory sync error", err)
		}
		if got := file.LastUsedInternalIndex(); got != 0 {
			t.Errorf("last issued index is %d, want 0", got)
		}
		reloaded, err := ReadKeysFile(params, path)
		if err != nil {
			t.Fatal(err)
		}
		if got := reloaded.LastUsedInternalIndex(); got != 1 {
			t.Errorf("visible file has index %d, want 1 after rename", got)
		}
	}

	openSyncDir = openDirectoryForSync
	if err := file.ReserveInternalIndex(file.LastUsedInternalIndex() + 1); err != nil {
		t.Fatal(err)
	}
	reloaded, err := ReadKeysFile(params, path)
	if err != nil {
		t.Fatal(err)
	}
	if memory, disk := file.LastUsedInternalIndex(), reloaded.LastUsedInternalIndex(); memory != 1 || disk != 1 {
		t.Errorf("retry reserved index %d in memory and %d on disk, want index 1", memory, disk)
	}
}

// seedKeysFile saves a keys file with MinimumSignatures 1 at path and returns its bytes.
func seedKeysFile(t *testing.T, path string) []byte {
	t.Helper()
	original := newTestFile(t, path, 1)
	if err := original.Save(); err != nil {
		t.Fatalf("seeding the original keys file: %+v", err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the original keys file: %+v", err)
	}
	return before
}

// requireKeysFileUnchanged checks that the keys file at path still holds exactly before, and still
// reads as the seeded file.
func requireKeysFileUnchanged(t *testing.T, path string, before []byte) {
	t.Helper()
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("the keys file is unreadable after a failed save: %+v", err)
	}
	if string(after) != string(before) {
		t.Fatalf("a failed save modified the existing keys file.\nbefore: %s\nafter:  %s", before, after)
	}

	// Intact is not enough - it has to still be usable.
	read, err := ReadKeysFile(&dagconfig.MainnetParams, path)
	if err != nil {
		t.Fatalf("the keys file no longer parses after a failed save: %+v", err)
	}
	if read.MinimumSignatures != 1 {
		t.Fatalf("the failed save's content leaked into the file: MinimumSignatures is %d, want 1",
			read.MinimumSignatures)
	}
}

// TestALeftoverTempFileDoesNotBreakReadingOrSaving covers the state a real crash leaves behind: the
// temp file from the interrupted save is still sitting in the directory. It must not be mistaken
// for the keys file, and it must not stop the next save from succeeding.
func TestALeftoverTempFileDoesNotBreakReadingOrSaving(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "keys.json")

	file := newTestFile(t, path, 1)
	if err := file.Save(); err != nil {
		t.Fatalf("Save: %+v", err)
	}

	// What a crash between CreateTemp and Rename leaves: a partial, unparseable temp file.
	leftover := filepath.Join(dir, "keys.json.tmp-123456")
	if err := os.WriteFile(leftover, []byte(`{"Version":4,"Encrypted`), 0o600); err != nil {
		t.Fatalf("writing the leftover temp file: %+v", err)
	}

	if _, err := ReadKeysFile(&dagconfig.MainnetParams, path); err != nil {
		t.Fatalf("a leftover temp file broke reading the real keys file: %+v", err)
	}

	next := newTestFile(t, path, 2)
	if err := next.Save(); err != nil {
		t.Fatalf("a leftover temp file broke the next save: %+v", err)
	}
	read, err := ReadKeysFile(&dagconfig.MainnetParams, path)
	if err != nil {
		t.Fatalf("ReadKeysFile after the next save: %+v", err)
	}
	if read.MinimumSignatures != 2 {
		t.Fatalf("the next save did not take effect: MinimumSignatures is %d, want 2",
			read.MinimumSignatures)
	}
}

func TestSaveIndexKeepsMemoryAndDiskConsistent(t *testing.T) {
	injected := errors.New("injected save failure")
	for _, tc := range []struct {
		name string
		fail func()
		want uint32
	}{
		{"rename", func() { renameFile = func(string, string) error { return injected } }, 2},
		{"directory sync", func() {
			openSyncDir = func(dir string) (syncDirectory, error) {
				directory, err := openDirectoryForSync(dir)
				if err != nil {
					return nil, err
				}
				return failingDirectorySync{directory, injected}, nil
			}
		}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "keys.json")
			file := newTestFile(t, path, 1)
			if err := file.SetLastUsedInternalIndex(2); err != nil {
				t.Fatal(err)
			}
			tc.fail()
			t.Cleanup(func() {
				renameFile = os.Rename
				openSyncDir = openDirectoryForSync
			})
			if err := file.SetLastUsedInternalIndex(3); !errors.Is(err, injected) {
				t.Fatalf("got %v, want the save failure", err)
			}
			saved, err := ReadKeysFile(&dagconfig.MainnetParams, path)
			if err != nil {
				t.Fatal(err)
			}
			if inMemory, onDisk := file.LastUsedInternalIndex(), saved.LastUsedInternalIndex(); inMemory != tc.want || onDisk != tc.want {
				t.Fatalf("indexes in memory and on disk are %d and %d, want both %d", inMemory, onDisk, tc.want)
			}
		})
	}
}
