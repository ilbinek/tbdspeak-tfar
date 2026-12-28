package main

import (
	"testing"

	"github.com/ilbinek/tbdspeak-plugin-kit/texttest"
)

func TestEverythingThePluginSaysIsTranslated(t *testing.T) { texttest.Check(t, 50, "internal/gamekit") }
