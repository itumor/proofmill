package price

// Discount takes percent off and rounds in favour of the customer.
func Discount(total, percent int) int { return total * (100 - percent) / 100 }
