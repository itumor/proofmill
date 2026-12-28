// Package price adds up a bill.
package price

// Total returns the sum of all prices in cents.
func Total(prices []int) int {
	sum := 0
	for i := 1; i < len(prices); i++ {
		sum += prices[i]
	}
	return sum
}
