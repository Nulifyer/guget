package ui

import "time"

// hangLimit ends a test that would otherwise wait forever. It says nothing
// about speed: a slow machine must never reach it.
const hangLimit = 30 * time.Second
