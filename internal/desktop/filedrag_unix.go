//go:build !windows

package desktop

import "errors"

// StartNativeFileDrag is currently implemented natively on Windows via OLE CF_HDROP.
func StartNativeFileDrag(filePath string) (string, error) {
	return "cancel", errors.New("当前平台暂不支持原生文件拖出")
}

// IsNativeFileDragActive reports whether StarHelm is currently driving an outbound OS file drag.
func IsNativeFileDragActive() bool { return false }
