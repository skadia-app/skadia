package workshop

import (
	"strings"
)

func moves(list ...string) string { return `{"moves":[` + strings.Join(list, ",") + `]}` }
