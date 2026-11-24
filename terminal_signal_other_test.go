//go:build !unix

package main_test

import "errors"

// raiseWindowChanged says that the window moved.
//
// There is no signal for that on this machine, and no terminal to pull:
// a scenario that asks for one is skipped.
func raiseWindowChanged() error {
	return errors.New("this machine cannot say that a window moved")
}
