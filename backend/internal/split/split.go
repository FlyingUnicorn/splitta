// Package split divides amounts between companies by shares. Amounts are in öre and shares in
// hundredths of a percent, so the arithmetic is exact apart from the one rounding per part, and
// what the other companies do not take stays with the source company.
package split

// Whole is 100%, in hundredths of a percent.
const Whole = 10_000

// Sum is the shares together.
func Sum(shares []int64) int64 {
	var sum int64
	for _, s := range shares {
		sum += s
	}

	return sum
}

// Line is one amount divided.
type Line struct {
	Total int64
	// Parts are the companies' amounts, in the order of the shares.
	Parts []int64
	// Kept is what stays with the source company: its own share and the rounding.
	Kept int64
}

// Divide splits total by the shares. Each part is rounded to the öre, halves away from zero;
// Kept is the rest, so the parts and Kept always add up to total.
func Divide(total int64, shares []int64) Line {
	line := Line{Total: total, Kept: total, Parts: make([]int64, 0, len(shares))}

	for _, s := range shares {
		part := Percentage(total, s)
		line.Parts = append(line.Parts, part)
		line.Kept -= part
	}

	return line
}

// Percentage is amount times share (hundredths of a percent), rounded halves away from zero.
func Percentage(amount, share int64) int64 {
	return roundDiv(amount*share, Whole)
}

func roundDiv(a, b int64) int64 {
	if a < 0 {
		return -((-a + b/2) / b)
	}

	return (a + b/2) / b
}
