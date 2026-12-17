package githubtest

import "time"

// MadeComment and CheckMade expose the review-comment check to the
// external test package.
type MadeComment = madeComment

var CheckMade = checkMade

// SetSleep replaces the wait between read tries, so a test can see the
// waits without sleeping.
func SetSleep(d *Driver, f func(time.Duration)) { d.sleep = f }
