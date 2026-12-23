package primitive

func FormatBool(value bool) string {
	if value {
		return "1"
	}
	return "0"
}
