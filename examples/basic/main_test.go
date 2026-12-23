package main

import "testing"

func TestRunnableExample(t *testing.T) {
	if err := run(); err != nil {
		t.Fatal(err)
	}
}
