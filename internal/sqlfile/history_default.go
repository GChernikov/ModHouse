//go:build !astresearch

package sqlfile

func historyWrites(o *Origin,l Located,raw string,create bool)error{legacyHistoryWrites(o,l,raw,create);return nil}
