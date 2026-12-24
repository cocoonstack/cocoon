package types

import "time"

// Image backend type names (Config.ImageType / Images.Type()).
const (
	ImageTypeOCI      = "oci"
	ImageTypeCloudImg = "cloudimg"
)

// Image represents metadata for a stored image entry.
type Image struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Type      string    `json:"type"`
	Size      int64     `json:"size"`
	CreatedAt time.Time `json:"created_at"`
}
