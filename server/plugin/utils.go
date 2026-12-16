// Copyright (c) 2018-present Mattermost, Inc. All Rights Reserved.
// See LICENSE.txt for license information.

package plugin

import (
	"bufio"
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mattermost/mattermost/server/public/pluginapi"

	"github.com/google/go-github/v54/github"
	"github.com/pkg/errors"
)

func getMentionSearchQuery(username string, orgs []string) string {
	return buildSearchQuery("is:open mentions:%v archived:false %v", username, orgs)
}

// getReviewSearchQuery returns the GitHub search query for a user's pending review requests.
// Drafts are excluded from the search results, but the SLA clock still runs through any draft
// period: review_requested webhooks are recorded regardless of draft state, so a PR that was
// review-requested while draft and later un-drafted retains its original SLA start time.
func getReviewSearchQuery(username string, orgs []string) string {
	return buildSearchQuery("is:pr is:open draft:false review-requested:%v archived:false %v", username, orgs)
}

func getYourPrsSearchQuery(username string, orgs []string) string {
	return buildSearchQuery("is:pr is:open author:%v archived:false %v", username, orgs)
}

func getYourAssigneeSearchQuery(username string, orgs []string) string {
	return buildSearchQuery("is:open assignee:%v archived:false %v", username, orgs)
}

func getIssuesSearchQuery(searchValue, searchTerm string) string {
	query := "is:open is:issue archived:false %v %v"
	searchField := ""
	if len(searchValue) != 0 {
		searchField = fmt.Sprintf("org:%v", searchValue)
	}

	// get all the issues which involve the user in case no organizational lock is set
	// else {
	// 	searchField = "involves:@me"
	// }

	return fmt.Sprintf(query, searchField, searchTerm)
}

func buildSearchQuery(query, username string, orgs []string) string {
	orgField := ""
	for _, org := range orgs {
		if len(org) != 0 {
			orgField = fmt.Sprintf("%s org:%s", orgField, org)
		}
	}

	return fmt.Sprintf(query, username, orgField)
}

func pad(src []byte) []byte {
	padding := aes.BlockSize - len(src)%aes.BlockSize
	padtext := bytes.Repeat([]byte{byte(padding)}, padding)
	return append(src, padtext...)
}

func unpad(src []byte) ([]byte, error) {
	length := len(src)
	if length == 0 {
		return nil, errors.New("unpad error: empty input")
	}

	unpadding := int(src[length-1])
	if unpadding < 1 || unpadding > aes.BlockSize || unpadding > length {
		return nil, errors.New("unpad error. This could happen when incorrect encryption key is used")
	}

	for i := length - unpadding; i < length; i++ {
		if src[i] != byte(unpadding) {
			return nil, errors.New("unpad error. This could happen when incorrect encryption key is used")
		}
	}

	return src[:(length - unpadding)], nil
}

func encrypt(key []byte, text string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", errors.Wrap(err, "could not create a cipher block, check key")
	}

	msg := pad([]byte(text))
	ciphertext := make([]byte, aes.BlockSize+len(msg))
	iv := ciphertext[:aes.BlockSize]
	if _, err := io.ReadFull(rand.Reader, iv); err != nil {
		return "", errors.Wrap(err, "readFull was unsuccessful, check buffer size")
	}

	cfb := cipher.NewCFBEncrypter(block, iv) //nolint:staticcheck,gosec // G407 false positive (iv is filled from crypto/rand above); SA1019: changing encryption would be a breaking change
	cfb.XORKeyStream(ciphertext[aes.BlockSize:], msg)
	finalMsg := base64.URLEncoding.EncodeToString(ciphertext)
	return finalMsg, nil
}

func decrypt(key []byte, text string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", errors.Wrap(err, "could not create a cipher block, check key")
	}

	decodedMsg, err := base64.URLEncoding.DecodeString(text)
	if err != nil {
		return "", errors.Wrap(err, "could not decode the message")
	}

	if (len(decodedMsg) % aes.BlockSize) != 0 {
		return "", errors.New("blocksize must be multiple of decoded message length")
	}

	iv := decodedMsg[:aes.BlockSize]
	msg := decodedMsg[aes.BlockSize:]

	cfb := cipher.NewCFBDecrypter(block, iv) //nolint:staticcheck // SA1019: changing encryption would be a breaking change
	cfb.XORKeyStream(msg, msg)

	unpadMsg, err := unpad(msg)
	if err != nil {
		return "", errors.Wrap(err, "unpad error, check key")
	}

	return string(unpadMsg), nil
}

func parseOwnerAndRepo(full, baseURL string) (string, string) {
	full = strings.TrimSuffix(strings.TrimSpace(strings.Replace(full, baseURL, "", 1)), "/")
	splitStr := strings.Split(full, "/")

	if len(splitStr) == 1 {
		owner := splitStr[0]
		return owner, ""
	}

	owner := splitStr[0]
	repo := splitStr[1]
	return owner, repo
}

func parseGitHubUsernamesFromText(text string) []string {
	usernameMap := map[string]bool{}
	usernames := []string{}

	for _, word := range strings.FieldsFunc(text, func(c rune) bool {
		return c != '-' && c != '@' && !unicode.IsLetter(c) && !unicode.IsNumber(c)
	}) {
		if len(word) < 2 || word[0] != '@' {
			continue
		}

		if word[1] == '-' || word[len(word)-1] == '-' {
			continue
		}

		if strings.Contains(word, "--") {
			continue
		}

		name := word[1:]
		if !usernameMap[name] {
			usernames = append(usernames, name)
			usernameMap[name] = true
		}
	}

	return usernames
}

func fixGithubNotificationSubjectURL(rawURL, issueNum string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		rawURL = strings.Replace(rawURL, "api.", "", 1)
		rawURL = strings.Replace(rawURL, "repos/", "", 1)
		rawURL = strings.Replace(rawURL, "/pulls/", "/pull/", 1)
		rawURL = strings.Replace(rawURL, "/commits/", "/commit/", 1)
		rawURL = strings.Replace(rawURL, "/api/v3", "", 1)
		return strings.Replace(rawURL, "comments/", issueNum+"#issuecomment-", 1)
	}

	parsed.Host = strings.Replace(parsed.Host, "api.", "", 1)

	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")
	prefixEnd, repoStart := -1, -1
	for i := 0; i+1 < len(parts); i++ {
		if parts[i] == "api" && parts[i+1] == "v3" {
			prefixEnd = i
			repoStart = i + 2
			if repoStart < len(parts) && parts[repoStart] == "repos" {
				repoStart++
			}
			break
		}
	}
	if repoStart == -1 {
		for i := range parts {
			if parts[i] == "repos" {
				prefixEnd = i
				repoStart = i + 1
				break
			}
		}
	}

	if repoStart != -1 && repoStart+2 <= len(parts) {
		baseParts := make([]string, 0, prefixEnd+2)
		baseParts = append(baseParts, parts[:prefixEnd]...)
		baseParts = append(baseParts, parts[repoStart], parts[repoStart+1])
		basePath := "/" + strings.Join(baseParts, "/")
		endpoint := parts[repoStart+2:]

		switch {
		case len(endpoint) == 3 && endpoint[0] == "issues" && endpoint[1] == "comments":
			parsed.Path = basePath + "/issues/" + issueNum
			parsed.Fragment = "issuecomment-" + endpoint[2]
			return parsed.String()
		case len(endpoint) == 3 && (endpoint[0] == "pulls" || endpoint[0] == "pull") && endpoint[1] == "comments":
			parsed.Path = basePath + "/pull/" + issueNum
			parsed.Fragment = "discussion_r" + endpoint[2]
			return parsed.String()
		case len(endpoint) == 2 && endpoint[0] == "comments":
			parsed.Path = basePath + "/commit/" + issueNum
			parsed.Fragment = "commitcomment-" + endpoint[1]
			return parsed.String()
		case len(endpoint) >= 1 && endpoint[0] == "pulls":
			endpoint = append([]string{"pull"}, endpoint[1:]...)
		case len(endpoint) >= 1 && endpoint[0] == "commits":
			endpoint = append([]string{"commit"}, endpoint[1:]...)
		}

		if len(endpoint) == 0 {
			parsed.Path = basePath
		} else {
			parsed.Path = basePath + "/" + strings.Join(endpoint, "/")
		}
		return parsed.String()
	}

	rawURL = parsed.String()
	rawURL = strings.Replace(rawURL, "repos/", "", 1)
	rawURL = strings.Replace(rawURL, "/pulls/", "/pull/", 1)
	rawURL = strings.Replace(rawURL, "/commits/", "/commit/", 1)
	rawURL = strings.Replace(rawURL, "/api/v3", "", 1)
	return rawURL
}

func fullNameFromOwnerAndRepo(owner, repo string) string {
	return fmt.Sprintf("%s/%s", owner, repo)
}

func isFlag(text string) bool {
	return strings.HasPrefix(text, "--")
}

func parseFlag(flag string) string {
	return strings.TrimPrefix(flag, "--")
}

// filterLines filters lines in a string from start to end.
func filterLines(s string, start, end int) (string, error) {
	scanner := bufio.NewScanner(strings.NewReader(s))
	var buf strings.Builder
	for i := 1; scanner.Scan() && i <= end; i++ {
		if i < start {
			continue
		}
		buf.Write(scanner.Bytes())
		buf.WriteByte(byte('\n'))
	}

	if err := scanner.Err(); err != nil {
		return "", errors.Wrap(err, "scanner error occurred")
	}
	return buf.String(), nil
}

// getLineNumbers return the start and end lines from an anchor tag
// of a github permalink.
func getLineNumbers(s string) (start, end int) {
	// split till -
	parts := strings.Split(s, "-")

	if len(parts) > 2 {
		return -1, -1
	}

	switch len(parts) {
	case 1:
		// just a single line
		l := getLine(parts[0])
		if l == -1 {
			return -1, -1
		}
		if l < permalinkLineContext {
			return 0, l + permalinkLineContext
		}
		return l - permalinkLineContext, l + permalinkLineContext
	case 2:
		// a line range
		start := getLine(parts[0])
		end := getLine(parts[1])
		if start > end && (start != -1 && end != -1) {
			return -1, -1
		}
		return start, end
	}
	return -1, -1
}

// getLine returns the line number in int from a string
// of form L<num>.
func getLine(s string) int {
	// check starting L and minimum length.
	if !strings.HasPrefix(s, "L") || len(s) < 2 {
		return -1
	}

	line, err := strconv.Atoi(s[1:])
	if err != nil {
		return -1
	}
	return line
}

// isInsideLink reports whether the given index in a string is preceded
// by zero or more space, then (, then ].
//
// It is a poor man's version of checking markdown hyperlinks without
// using a full-blown markdown parser. The idea is to quickly confirm
// whether a permalink is inside a markdown link or not. Something like
// "text ]( permalink" is rare enough. Even then, it is okay if
// there are false positives, but there cannot be any false negatives.
//
// Note: it is fine to go one byte at a time instead of one rune because
// we are anyways looking for ASCII chars.
func isInsideLink(msg string, index int) bool {
	stage := 0 // 0 is looking for space or ( and 1 for ]

	for i := index; i > 0; i-- {
		char := msg[i-1]
		switch stage {
		case 0:
			if char == ' ' {
				continue
			}
			if char == '(' {
				stage++
				continue
			}
			return false
		case 1:
			if char == ']' {
				return true
			}
			return false
		}
	}
	return false
}

// getCodeMarkdown returns the constructed markdown for a permalink.
func getCodeMarkdown(user, repo, repoPath, word, lines string, isTruncated bool) string {
	user = strings.ReplaceAll(user, "_", "\\_")
	repo = strings.ReplaceAll(repo, "_", "\\_")
	repoPath = strings.ReplaceAll(repoPath, "_", "\\_")
	final := fmt.Sprintf("\n[%s/%s/%s](%s)\n", user, repo, repoPath, word)
	ext := path.Ext(repoPath)
	// remove the preceding dot
	if len(ext) > 1 {
		ext = strings.TrimPrefix(ext, ".")
	}
	final += "```" + ext + "\n"
	final += lines
	if isTruncated { // add an ellipsis if lines were cut off
		final += "...\n"
	}
	final += "```\n"
	return final
}

// getToDoDisplayText returns the text to be displayed in todo listings.
func getToDoDisplayText(baseURL, title, url, notifType string, repository *github.Repository) string {
	var owner, repo, repoURL, titlePart string
	if repository == nil {
		owner, repo = parseOwnerAndRepo(url, baseURL)
		repoURL = fmt.Sprintf("%s%s/%s", baseURL, owner, repo)
	} else {
		owner = repository.GetOwner().GetLogin()
		repo = repository.GetName()
		repoURL = repository.GetHTMLURL()
	}

	repoWords := strings.Split(repo, "-")
	if len(repo) > 20 && len(repoWords) > 1 {
		repo = "..." + repoWords[len(repoWords)-1]
	}
	repoPart := fmt.Sprintf("[%s/%s](%s)", owner, repo, repoURL)

	if len(title) > 80 {
		title = strings.TrimSpace(title[:80]) + "..."
	}

	titlePart = fmt.Sprintf(": %s", title)
	if url != "" {
		titlePart = fmt.Sprintf(": [%s](%s)", title, url)
	}

	if notifType == "" {
		return fmt.Sprintf("* %s %s\n", repoPart, titlePart)
	}

	return fmt.Sprintf("* %s %s %s\n", repoPart, notifType, titlePart)
}

const (
	slaDayTypeCalendar = "calendar"
	slaDayTypeBusiness = "business"
)

func normalizeSLADayType(dayType string) string {
	if strings.EqualFold(strings.TrimSpace(dayType), slaDayTypeBusiness) {
		return slaDayTypeBusiness
	}
	return slaDayTypeCalendar
}

func isWeekend(t time.Time) bool {
	wd := t.Weekday()
	return wd == time.Saturday || wd == time.Sunday
}

// addBusinessDays returns start advanced by n weekdays (Mon–Fri). Weekends are skipped.
func addBusinessDays(start time.Time, n int) time.Time {
	d := start
	for remaining := n; remaining > 0; {
		d = d.AddDate(0, 0, 1)
		if !isWeekend(d) {
			remaining--
		}
	}
	return d
}

// slaDiffDays returns dueDate minus today in calendar days (negative when the review is overdue).
// dayType controls how the due date is computed from targetDays; the returned difference is always calendar days.
func slaDiffDays(createdAt github.Timestamp, targetDays int, now time.Time, dayType string) int {
	if targetDays <= 0 || createdAt.IsZero() {
		return 0
	}

	c := createdAt.UTC()
	createdDay := time.Date(c.Year(), c.Month(), c.Day(), 0, 0, 0, 0, time.UTC)
	var dueDay time.Time
	if normalizeSLADayType(dayType) == slaDayTypeBusiness {
		dueDay = addBusinessDays(createdDay, targetDays)
	} else {
		dueDay = createdDay.AddDate(0, 0, targetDays)
	}

	n := now.UTC()
	todayDay := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)

	return int(dueDay.Sub(todayDay) / (24 * time.Hour))
}

// formatChannelOverduePRBody formats the per-PR portion of an overdue-SLA digest line:
// "<owner>/<repo> - [<title>](<url>)". The reviewer column and list-bullet prefix are
// composed by the caller so the digest can group several of a reviewer's overdue PRs under
// a single reviewer header without duplicating their @-mention on every row. When owner/repo
// cannot be parsed from htmlURL the raw URL is used as the repo display, so nothing renders
// as a bare " / ". Long titles are truncated to 200 chars + "...".
func formatChannelOverduePRBody(title, htmlURL, baseURL string) string {
	owner, repo := parseOwnerAndRepo(htmlURL, baseURL)
	repoDisplay := fmt.Sprintf("%s/%s", owner, repo)
	if owner == "" || repo == "" {
		repoDisplay = htmlURL
	}
	if len(title) > 200 {
		title = strings.TrimSpace(title[:200]) + "..."
	}
	titleDisplay := title
	if htmlURL != "" {
		titleDisplay = fmt.Sprintf("[%s](%s)", escapeMarkdownLinkText(title), htmlURL)
	}
	return fmt.Sprintf("%s - %s", repoDisplay, titleDisplay)
}

// truncateMessageAtRunes shortens message to at most maxRunes runes, appending marker when clipped.
// Truncation is rune-aware so multibyte UTF-8 sequences are not split.
func truncateMessageAtRunes(message string, maxRunes int, marker string) string {
	if maxRunes <= 0 {
		return ""
	}
	if utf8.RuneCountInString(message) <= maxRunes {
		return message
	}
	markerRunes := utf8.RuneCountInString(marker)
	keep := maxRunes - markerRunes
	if keep <= 0 {
		runes := []rune(marker)
		if len(runes) > maxRunes {
			return string(runes[:maxRunes])
		}
		return marker
	}
	return string([]rune(message)[:keep]) + marker
}

// escapeMarkdownLinkText escapes characters that would break a markdown link's display text.
// We only escape `]` and `\` so that titles containing brackets (common in JIRA-prefixed PRs)
// do not terminate the link early.
func escapeMarkdownLinkText(s string) string {
	if s == "" {
		return s
	}
	r := strings.NewReplacer(`\`, `\\`, `]`, `\]`)
	return r.Replace(s)
}

// reviewSLAMarkdown returns a Markdown SLA suffix for Mattermost posts and whether the review is overdue.
func reviewSLAMarkdown(createdAt github.Timestamp, targetDays int, now time.Time, dayType string) (suffix string, overdue bool) {
	if targetDays <= 0 || createdAt.IsZero() {
		return "", false
	}

	diffDays := slaDiffDays(createdAt, targetDays, now, dayType)

	if diffDays < 0 {
		overdueCount := -diffDays
		unit := "days"
		if overdueCount == 1 {
			unit = "day"
		}
		return fmt.Sprintf(` **(:calendar: %d %s overdue)**`, overdueCount, unit), true
	}
	if diffDays == 0 {
		return ` *(:calendar: Due today)*`, false
	}
	unit := "days"
	if diffDays == 1 {
		unit = "day"
	}
	return fmt.Sprintf(` *(:calendar: Due in %d %s)*`, diffDays, unit), false
}

// isValidURL checks if a given URL is a valid URL with a host and a http or http scheme.
func isValidURL(rawURL string) error {
	u, err := url.ParseRequestURI(rawURL)
	if err != nil {
		return err
	}

	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.Errorf("URL schema must either be %q or %q", "http", "https")
	}

	if u.Host == "" {
		return errors.New("URL must contain a host")
	}

	return nil
}

func buildPluginURL(client *pluginapi.Client, elem ...string) (string, error) {
	siteURL, err := getSiteURL(client)
	if err != nil {
		return "", err
	}

	redirectURL, err := url.JoinPath(siteURL, append([]string{"plugins", Manifest.Id}, elem...)...)
	if err != nil {
		return "", errors.Wrap(err, "failed to build pluginURL")
	}

	return redirectURL, nil
}

func getSiteURL(client *pluginapi.Client) (string, error) {
	siteURL := client.Configuration.GetConfig().ServiceSettings.SiteURL
	if siteURL == nil || *siteURL == "" {
		return "", errors.New("siteURL is not set. Please set it and restart the plugin")
	}

	return strings.TrimSuffix(*siteURL, "/"), nil
}

// lastN returns the last n characters of a string, with the rest replaced by *.
// At most 3 characters are replaced. The rest is cut off.
func lastN(s string, n int) string {
	if n < 0 {
		return ""
	}

	out := []byte(s)
	if len(out) > n+3 {
		out = out[len(out)-n-3:]
	}
	for i := range out {
		if i < len(out)-n {
			out[i] = '*'
		}
	}

	return string(out)
}
