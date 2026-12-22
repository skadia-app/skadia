package shadowfs

import (
	"fmt"
	"path"
	"strings"

	"github.com/google/uuid"
)

// ExportAttachmentPath identifies an exported registry record independently of
// its display name. Companions append their suffix to this exact path.
func ExportAttachmentPath(fileID, fileType, fileName, status string) (string, error) {
	id, err := uuid.Parse(fileID)
	if err != nil {
		return "", fmt.Errorf("shadowfs: invalid export file identity")
	}
	if status != "active" && status != "archived" {
		return "", fmt.Errorf("shadowfs: invalid export file status")
	}
	legacy, err := LegacyExportAttachmentPath(fileType, fileName, status)
	if err != nil {
		return "", err
	}
	return path.Dir(legacy) + "/" + id.String() + "/" + path.Base(legacy), nil
}

// LegacyExportAttachmentPath is the canonical files/ name used before exports
// included the registry ID. It is also the logical name of older native blobs.
func LegacyExportAttachmentPath(fileType, fileName, status string) (string, error) {
	base := path.Base(fileName)
	valid := func(s string) bool {
		return s != "" && s != "." && !strings.Contains(s, "..") && !strings.ContainsAny(s, "/\\\x00")
	}
	if !valid(fileType) || !valid(base) {
		return "", fmt.Errorf("shadowfs: invalid export attachment name")
	}
	prefix := "files/"
	switch status {
	case "", "active":
	case "archived":
		prefix += "_versions/"
	default:
		return "", fmt.Errorf("shadowfs: invalid export file status")
	}
	return prefix + fileType + "/" + base, nil
}
