package content

import (
	"slices"
	"testing"
)

func TestImportCSVFindsEmailColumnAndReportsRejectedRows(t *testing.T) {
	result, err := ImportCSV("\ufeffИмя;Email\r\n\"Иван; Петров\";USER@example.com\r\nДубль;user@example.com\r\nНеверный;не адрес\r\nЕщё;next@example.org\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.Addresses, []string{"user@example.com", "next@example.org"}) ||
		result.Duplicates != 1 || result.Invalid != 1 || !slices.Equal(result.InvalidLines, []int{4}) {
		t.Fatalf("unexpected CSV import: %+v", result)
	}
}
