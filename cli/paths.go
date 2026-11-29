package cli

import (
	"fmt"
	"path/filepath"
	"strings"
)

// The settings form accepts one literal path first, then a quoted or Finder-
// escaped path. Shell commands are handled by the user's shell, never here.
func folderInputPath(input, directory string) (string, error) {
	resolve := func(path string) (string, error) {
		if path == "" {
			return "", fmt.Errorf("请输入一个文件夹路径")
		}
		path = expandHome(path)
		if !filepath.IsAbs(path) {
			path = filepath.Join(directory, path)
		}
		roots, err := NormalizeRoots([]string{path})
		if err != nil {
			return "", err
		}
		return roots[0], nil
	}
	if input == "" || strings.ContainsAny(input, "\x00\r\n") {
		return "", fmt.Errorf("请输入一个文件夹路径")
	}
	if path, err := resolve(input); err == nil {
		return path, nil
	}
	var words []string
	var word strings.Builder
	var quote rune
	active, escaped := false, false
	for _, r := range input {
		if escaped {
			word.WriteRune(r)
			escaped, active = false, true
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped, active = true, true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
			continue
		}
		if r == '\'' || r == '"' {
			quote, active = r, true
			continue
		}
		if r == ' ' || r == '\t' {
			if active {
				words = append(words, word.String())
				word.Reset()
				active = false
			}
			continue
		}
		word.WriteRune(r)
		active = true
	}
	if quote != 0 || escaped {
		return "", fmt.Errorf("路径的引号或反斜杠尚未闭合")
	}
	if active {
		words = append(words, word.String())
	}
	if len(words) != 1 {
		return "", fmt.Errorf("此处每次添加一个目录；多个目录可在终端使用 lightson add 路径1 路径2")
	}
	return resolve(words[0])
}
