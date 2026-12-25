package fileinput

import (
	"os"

	"golang.org/x/sys/windows"
)

// SingleLink reports a file with one name that is not a link to another.
func SingleLink(f *os.File) bool {
	var info windows.ByHandleFileInformation
	return windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &info) == nil && info.NumberOfLinks == 1 && info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT == 0
}
