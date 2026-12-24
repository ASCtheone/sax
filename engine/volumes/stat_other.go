//go:build !unix

package volumes

import "io/fs"

// idOf: no hard links are detected here.
func idOf(fs.FileInfo) (fileID, bool) { return fileID{}, false }

// ownerOf: owners are a Unix notion.
func ownerOf(fs.FileInfo) (uid, gid int, ok bool) { return 0, 0, false }
