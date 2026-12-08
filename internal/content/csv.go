package content

import (
	"encoding/csv"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

type CSVContacts struct {
	Addresses           []string
	Duplicates, Invalid int
	InvalidLines        []int
}

func emailCell(value string) (string, bool) {
	value = strings.ToLower(strings.TrimSpace(value))
	addresses, err := Addresses(value)
	if err != nil || len(addresses) != 1 || addresses[0] != value {
		return "", false
	}
	return value, true
}

func ImportCSV(source string) (CSVContacts, error) {
	var result CSVContacts
	source = strings.TrimPrefix(source, "\ufeff")
	if !utf8.ValidString(source) || strings.ContainsRune(source, 0) {
		return result, errors.New("сохраните CSV в кодировке UTF-8")
	}
	reader, columns, first, header, err := csvColumns(source)
	if err != nil {
		return result, err
	}
	seen := make(map[string]bool)
	record := func(fields []string) {
		address := ""
		var valid bool
		if columns < len(fields) {
			address, valid = emailCell(fields[columns])
		}
		if !valid {
			result.Invalid++
			if len(result.InvalidLines) < 10 {
				line, _ := reader.FieldPos(0)
				result.InvalidLines = append(result.InvalidLines, line)
			}
			return
		}
		if seen[address] {
			result.Duplicates++
			return
		}
		seen[address] = true
		result.Addresses = append(result.Addresses, address)
	}
	if !header {
		record(first)
	}
	for {
		fields, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return result, errors.New("CSV содержит строку с неверным форматом")
		}
		record(fields)
		if len(result.Addresses) > 10000 {
			return result, errors.New("в группу можно добавить до 10 000 адресов")
		}
	}
	return result, nil
}

func csvColumns(source string) (*csv.Reader, int, []string, bool, error) {
	var fallback *csv.Reader
	var fallbackRow []string
	for _, delimiter := range []rune{',', ';', '\t'} {
		reader := csv.NewReader(strings.NewReader(source))
		reader.Comma = delimiter
		reader.FieldsPerRecord = -1
		row, err := reader.Read()
		if err != nil {
			continue
		}
		for column, field := range row {
			switch strings.ToLower(strings.TrimSpace(field)) {
			case "email", "e-mail", "email address", "электронная почта", "почта":
				return reader, column, row, true, nil
			}
		}
		if len(row) == 1 && fallback == nil {
			fallback, fallbackRow = reader, row
		}
	}
	if fallback != nil {
		return fallback, 0, fallbackRow, false, nil
	}
	return nil, 0, nil, false, errors.New("добавьте столбец Email в CSV-файл")
}
