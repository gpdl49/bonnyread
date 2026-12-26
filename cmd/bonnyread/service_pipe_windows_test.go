package main

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func currentUserSID(t *testing.T) string {
	t.Helper()
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		t.Fatal(err)
	}
	return user.User.Sid.String()
}

// localEndpointGet sends one HTTP/1.1 request over a named pipe.
func localEndpointGet(pipe, path string) (int, string, error) {
	name, err := windows.UTF16PtrFromString(pipe)
	if err != nil {
		return 0, "", err
	}
	var handle windows.Handle
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		// The pipe DACL grants clients these bits only; GENERIC_WRITE would
		// also ask for FILE_CREATE_PIPE_INSTANCE and be denied.
		handle, err = windows.CreateFile(name, windows.FILE_READ_DATA|windows.FILE_WRITE_DATA|
			windows.FILE_READ_ATTRIBUTES|windows.READ_CONTROL|windows.SYNCHRONIZE, 0, nil,
			windows.OPEN_EXISTING, windows.SECURITY_SQOS_PRESENT|windows.SECURITY_IDENTIFICATION, 0)
		if err == nil || time.Now().After(deadline) ||
			!(errors.Is(err, windows.ERROR_PIPE_BUSY) || errors.Is(err, windows.ERROR_FILE_NOT_FOUND)) {
			break
		}
	}
	if err != nil {
		return 0, "", err
	}
	conn := os.NewFile(uintptr(handle), pipe)
	defer conn.Close()
	request, err := http.NewRequest(http.MethodGet, "http://bonnyread"+path, nil)
	if err != nil {
		return 0, "", err
	}
	request.Close = true
	if err := request.Write(conn); err != nil {
		return 0, "", err
	}
	response, err := http.ReadResponse(bufio.NewReader(conn), request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	return response.StatusCode, string(body), nil
}
