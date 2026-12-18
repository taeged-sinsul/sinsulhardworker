//go:build !windows

package windows

import "errors"

var errUnavailable = errors.New("Windows required")

type Startup struct{}

func (Startup) SetEnabled(bool) error            { return errUnavailable }
func (Startup) Enabled() (bool, error)           { return false, errUnavailable }
func (Startup) Approved() (bool, error)          { return false, errUnavailable }
func (Startup) Command() (string, string, error) { return "", "", errUnavailable }
func Protect([]byte) ([]byte, error)             { return nil, errUnavailable }
func Unprotect([]byte) ([]byte, error)           { return nil, errUnavailable }
