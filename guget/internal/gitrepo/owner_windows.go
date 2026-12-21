//go:build windows

package gitrepo

import "golang.org/x/sys/windows"

// ownedByCurrentUser follows git's ownership check for safe.directory: the
// path's owner must be the current user. Other owners git may still accept
// (such as Administrators) are left to git.
func ownedByCurrentUser(path string) (bool, error) {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false, err
	}
	owner, _, err := sd.Owner()
	if err != nil {
		return false, err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return false, err
	}
	return owner.Equals(user.User.Sid), nil
}
