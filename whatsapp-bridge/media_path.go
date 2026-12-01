package main

import "strings"

func mediaURLOrDirectPath(url, directPath string) string {
	directPath = strings.TrimSpace(directPath)
	url = strings.TrimSpace(url)
	if strings.HasPrefix(directPath, "/") {
		return directPath
	}
	if url != "" {
		return url
	}
	return directPath
}
