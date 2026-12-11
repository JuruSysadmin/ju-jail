//go:build !linux

package main

import "errors"

func localMode(args []string) (bool, error) {
	if len(args) != 0 && (args[0] == "api" || args[0] == "supervisor") {
		return true, errors.New("local sandbox API requires Linux")
	}
	return false, nil
}
