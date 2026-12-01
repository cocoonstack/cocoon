package gc

import "maps"

type usedBlobIDs interface {
	UsedBlobIDs() map[string]struct{}
}

type activeVMIDs interface {
	ActiveVMIDs() map[string]struct{}
}

// BlobIDs unions the blob hex IDs of every peer snapshot that implements UsedBlobIDs.
func BlobIDs(others map[string]any) map[string]struct{} {
	return collect(others, usedBlobIDs.UsedBlobIDs)
}

// VMIDs unions the active VM IDs of every peer snapshot that implements ActiveVMIDs.
func VMIDs(others map[string]any) map[string]struct{} {
	return collect(others, activeVMIDs.ActiveVMIDs)
}

func collect[I any](others map[string]any, ids func(I) map[string]struct{}) map[string]struct{} {
	result := make(map[string]struct{})
	for _, snap := range others {
		if s, ok := snap.(I); ok {
			maps.Copy(result, ids(s))
		}
	}
	return result
}
