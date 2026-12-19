package split

import "testing"

func TestDivideKeepsTheRestAndTheRounding(t *testing.T) {
	line := Divide(100, []int64{3333, 3333, 3334}) // 1,00 kr

	if got := line.Parts; got[0] != 33 || got[1] != 33 || got[2] != 33 {
		t.Errorf("parts %v", got)
	}

	if line.Kept != 1 {
		t.Errorf("kept %d, want the öre of rounding", line.Kept)
	}
}

func TestDivideUnderWholeLeavesTheSourceItsShare(t *testing.T) {
	line := Divide(1_000_000, []int64{4000, 3000})

	if line.Parts[0] != 400_000 || line.Parts[1] != 300_000 || line.Kept != 300_000 {
		t.Errorf("got %+v", line)
	}
}

func TestDivideNegativeRoundsAwayFromZero(t *testing.T) {
	line := Divide(-5, []int64{5000})

	if line.Parts[0] != -3 || line.Kept != -2 {
		t.Errorf("got %+v", line)
	}
}

func TestDivideWithoutShares(t *testing.T) {
	line := Divide(123, nil)

	if len(line.Parts) != 0 || line.Kept != 123 {
		t.Errorf("got %+v", line)
	}
}
