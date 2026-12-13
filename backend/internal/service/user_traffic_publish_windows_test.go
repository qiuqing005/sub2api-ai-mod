package service

import (
	"testing"
	"unsafe"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func assertPrivateTrafficFile(t *testing.T, path string) {
	t.Helper()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	require.NoError(t, err)
	control, _, err := sd.Control()
	require.NoError(t, err)
	require.NotZero(t, control&windows.SE_DACL_PROTECTED)
	acl, _, err := sd.DACL()
	require.NoError(t, err)
	require.NotNil(t, acl)
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	require.NoError(t, err)
	allowed := map[string]bool{}
	for i := uint16(0); i < acl.AceCount; i++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		require.NoError(t, windows.GetAce(acl, uint32(i), &ace))
		require.EqualValues(t, windows.ACCESS_ALLOWED_ACE_TYPE, ace.Header.AceType)
		allowed[(*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()] = true
	}
	expected := map[string]bool{user.User.Sid.String(): true, "S-1-5-18": true}
	require.Equal(t, expected, allowed)
}
