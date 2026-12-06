package db

import "testing"

func TestStripDefiner(t *testing.T) {
	in := "CREATE ALGORITHM=UNDEFINED DEFINER=`root`@`localhost` SQL SECURITY DEFINER VIEW `v` AS select 1"
	if got := StripDefiner(in); got != "CREATE ALGORITHM=UNDEFINED SQL SECURITY DEFINER VIEW `v` AS select 1" {
		t.Errorf("%q", got)
	}
	if got := StripDefiner("CREATE DEFINER=`a b`@`%` PROCEDURE p() SELECT 1"); got != "CREATE PROCEDURE p() SELECT 1" {
		t.Errorf("%q", got)
	}
}
