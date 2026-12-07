package route53record

import (
	"fmt"
	"strconv"
)

func sprint(v any) string { return fmt.Sprintf("%+v", v) }

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
