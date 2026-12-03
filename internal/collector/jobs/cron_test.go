package jobs

import "testing"

func TestValidateCron(t *testing.T) {
	valid := []string{
		"0 5 * * * *", "0 0 */6 * * *", "0 0 5 * * 1", "0 0 0 1-15 * MON-FRI",
		"@hourly", "@weekly", "@every 1s", "@every 90m",
	}
	invalid := []string{
		"", "5 * * * *", "0 5 * * * * *", "@every 500ms", "@every x",
		"@sometimes", "0 60 * * * *", "x 5 * * * *",
		"@every  5s", "@every 5s ",
	}
	for _, e := range valid {
		if err := ValidateCron(e); err != nil {
			t.Errorf("ValidateCron(%q) = %v, want nil", e, err)
		}
	}
	for _, e := range invalid {
		if err := ValidateCron(e); err == nil {
			t.Errorf("ValidateCron(%q) = nil, want error", e)
		}
	}
}
