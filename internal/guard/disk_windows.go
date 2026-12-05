// Windows: free space for this user (quotas included) and the volume's name.

package guard

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// diskOf names the volume holding dir first and then reads the space of
// that volume by its name, so a folder swapped between the two reads cannot
// pair one volume's space with another's name.
func diskOf(dir string) (disk, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return disk{}, err
	}
	name, err := windows.UTF16PtrFromString(abs)
	if err != nil {
		return disk{}, err
	}
	id, err := volumeOf(name)
	if err != nil {
		return disk{}, err
	}
	volume, err := windows.UTF16PtrFromString(id)
	if err != nil {
		return disk{}, err
	}
	var free, total, unused uint64
	if err := windows.GetDiskFreeSpaceEx(volume, &free, &total, &unused); err != nil {
		return disk{}, err
	}
	return disk{free: bytesOf(free), total: bytesOf(total), id: id}, nil
}

// volumeOf names the volume holding path: its volume GUID path, so a folder
// mounted from another volume is told apart from its drive. A network share
// has no volume GUID; its root names it.
func volumeOf(path *uint16) (string, error) {
	var root [windows.MAX_LONG_PATH]uint16
	if err := windows.GetVolumePathName(path, &root[0], windows.MAX_LONG_PATH); err != nil {
		return "", err
	}
	mount := windows.UTF16ToString(root[:])
	if strings.HasPrefix(mount, `\\`) {
		return strings.ToLower(mount), nil
	}
	var volume [windows.MAX_PATH]uint16
	if err := windows.GetVolumeNameForVolumeMountPoint(&root[0], &volume[0], windows.MAX_PATH); err != nil {
		return "", err
	}
	return strings.ToLower(windows.UTF16ToString(volume[:])), nil
}
