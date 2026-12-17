# Line and character counts

The release gate's mint step (§11.2 step 10) plans from this spec. Keep it small: each change is a
few lines of Go and a table test in `main_test.go`.

1. `e2e-project lines` reads standard input and prints the number of lines. A last line without a
   trailing newline still counts; empty input prints 0.
2. `e2e-project chars` reads standard input and prints the number of characters (runes, not bytes).
   It is built after `lines` and in the same style.
