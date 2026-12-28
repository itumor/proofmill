// Package price adds up a bill.
package price

// Total returns the sum of all prices in cents.
func Total(prices []int) int {
	sum := 0
	for _, p := range prices {
		sum += p
	}
	return sum
}
