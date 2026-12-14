package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v3"
)

// Media (A5, H13): the files on the viewer's tasks. A folder is a project,
// or a division's tasks outside any project; inside it, one folder per task
// with files. A task's files are its attachments and its proofs. Archived
// tasks are left out, as in every tab. Ported from tasko-cloudflare
// src/media.ts.
//
// The bytes live under MEDIA_DIR, and uploads in Google Drive behind it
// (drive.go; they were in R2, 0019). The app gets a
// link signed here that lasts an hour, so an image widget can load it
// without the login token.

// mediaFiles is every file of a task, with when it last changed.
const mediaFiles = `SELECT task_id, COALESCE(updated_at, created_at) at FROM attachments
	UNION ALL SELECT task_id, COALESCE(updated_at, created_at) FROM proofs`

type mediaFolder struct {
	Kind        string  `json:"kind"`
	ID          int64   `json:"id"`
	Name        string  `json:"name"`
	Division    *string `json:"division,omitempty"`
	Files       int64   `json:"files"`
	LastUpdated *string `json:"lastUpdated"`
}

func (s *server) mediaFolders(c fiber.Ctx) error {
	me := viewer(c).ID
	folders := func(kind, query string) ([]mediaFolder, error) {
		rows, err := s.db.Query(query, me)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		list := []mediaFolder{}
		for rows.Next() {
			f := mediaFolder{Kind: kind}
			dest := []any{&f.ID, &f.Name, &f.Files, &f.LastUpdated}
			if kind == "project" {
				f.Division = new(string)
				dest = []any{&f.ID, &f.Name, f.Division, &f.Files, &f.LastUpdated}
			}
			if err := rows.Scan(dest...); err != nil {
				return nil, err
			}
			f.LastUpdated = iso(f.LastUpdated)
			list = append(list, f)
		}
		return list, rows.Err()
	}
	projects, err := folders("project", `WITH f AS (`+mediaFiles+`)
		SELECT p.id, p.name, (SELECT x.name FROM divisions x WHERE x.id = p.division_id), COUNT(f.task_id), MAX(f.at)
		FROM projects p
		LEFT JOIN tasks t ON t.project_id = p.id AND t.cancelled_date IS NULL
		LEFT JOIN f ON f.task_id = t.id
		WHERE `+visibleProject+`
		GROUP BY p.id ORDER BY p.name COLLATE utf8mb4_bin, p.id`)
	if err != nil {
		return err
	}
	divisions, err := folders("division", `WITH f AS (`+mediaFiles+`)
		SELECT d.id, d.name, COUNT(f.task_id), MAX(f.at)
		FROM divisions d
		LEFT JOIN tasks t ON t.division_id = d.id AND t.project_id IS NULL AND t.cancelled_date IS NULL
		LEFT JOIN f ON f.task_id = t.id
		WHERE `+visibleDivision+`
		GROUP BY d.id ORDER BY d.name, d.id`)
	if err != nil {
		return err
	}
	return c.JSON(fiber.Map{"projects": projects, "divisions": divisions})
}

type taskFolder struct {
	TaskID      int64   `json:"taskId"`
	Code        *string `json:"code"`
	Name        string  `json:"name"`
	Files       int64   `json:"files"`
	LastUpdated *string `json:"lastUpdated"`
}

// mediaFolder is one folder's task folders: the tasks in it that have
// files, newest first.
func (s *server) mediaFolder(c fiber.Ctx) error {
	kind := c.Params("kind")
	if kind != "project" && kind != "division" {
		return errNoRoute
	}
	id, err := numParam(c, "id")
	if err != nil {
		return err
	}
	if err := assertMember(s.db, kind, id, viewer(c).ID); err != nil {
		return err
	}
	table, inFolder := "divisions", "t.project_id IS NULL AND t.division_id = ?"
	if kind == "project" {
		table, inFolder = "projects", "t.project_id = ?"
	}
	var name string
	if err := s.db.QueryRow("SELECT name FROM "+table+" WHERE id = ?", id).Scan(&name); err != nil {
		return err
	}
	rows, err := s.db.Query(`WITH f AS (`+mediaFiles+`)
		SELECT t.id, t.code, t.name, COUNT(*), MAX(f.at) last
		FROM tasks t JOIN f ON f.task_id = t.id
		WHERE `+inFolder+` AND t.cancelled_date IS NULL
		GROUP BY t.id ORDER BY last DESC, t.id DESC`, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	tasks := []taskFolder{}
	for rows.Next() {
		var f taskFolder
		if err := rows.Scan(&f.TaskID, &f.Code, &f.Name, &f.Files, &f.LastUpdated); err != nil {
			return err
		}
		f.LastUpdated = iso(f.LastUpdated)
		tasks = append(tasks, f)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return c.JSON(struct {
		Kind  string       `json:"kind"`
		ID    int64        `json:"id"`
		Name  string       `json:"name"`
		Tasks []taskFolder `json:"tasks"`
	}{kind, id, name, tasks})
}

var imageName = regexp.MustCompile(`(?i)\.(png|jpe?g|gif|webp|heic|heif|bmp|svg)$`)
var linkFile = regexp.MustCompile(`(?i)^https?://`)

func isLink(file string) bool { return linkFile.MatchString(file) }

// fileType: a link, an image, or else a document.
func fileType(file string, mimeType *string) string {
	switch {
	case isLink(file):
		return "link"
	case (mimeType != nil && strings.HasPrefix(*mimeType, "image/")) || imageName.MatchString(file):
		return "image"
	}
	return "document"
}

// fileKinds is the web app's chips: Images and Documents; a link shows
// only under All.
var fileKinds = map[string]string{"all": "", "images": "image", "documents": "document"}

type mediaFile struct {
	ID         string  `json:"id"`
	Source     string  `json:"source"`
	Name       string  `json:"name"`
	Type       string  `json:"type"`
	Size       *int64  `json:"size"`
	Mime       *string `json:"mime"`
	Width      *int64  `json:"width"`
	Height     *int64  `json:"height"`
	URL        string  `json:"url"`
	UploadedAt *string `json:"uploadedAt"`
	Uploader   idName  `json:"uploader"`
}

// describe fills in what a row's file is to the app: its type, its name and a
// link that opens it. Source and the plain columns are set already.
func (s *server) describe(c fiber.Ctx, f *mediaFile, rowID int64, file string, original *string) {
	f.Type = fileType(file, f.Mime)
	f.ID = fmt.Sprintf("%s-%d", f.Source, rowID)
	f.UploadedAt = iso(f.UploadedAt)
	if isLink(file) {
		if u, err := url.Parse(file); err == nil {
			f.Name = u.Host
		}
		f.URL = file
		return
	}
	f.Name = file[strings.LastIndex(file, "/")+1:]
	if original != nil {
		f.Name = *original
	}
	f.URL = signedURL(s.cfg.mediaURLKey, c.BaseURL(), f.ID, time.Now())
}

// taskFiles is a task's files, newest first. `kind` is all (the default),
// images or documents.
func (s *server) taskFiles(c fiber.Ctx) error {
	only, ok := fileKinds[c.Query("kind", "all")]
	if !ok {
		return bad("kind is all, images or documents")
	}
	t, err := s.teamTask(c)
	if err != nil {
		return err
	}
	var code *string
	if err := s.db.QueryRow("SELECT code FROM tasks WHERE id = ?", t.ID).Scan(&code); err != nil {
		return err
	}
	rows, err := s.db.Query(`SELECT 'attachment' source, a.id id, a.file, a.original_name, a.size, a.mime, a.width, a.height,
			COALESCE(a.updated_at, a.created_at) at, u.id uploader_id, u.name uploader_name
		FROM attachments a JOIN users u ON u.id = a.user_id WHERE a.task_id = ?
		UNION ALL
		SELECT 'proof', p.id, p.file, p.original_name, p.size, NULL, NULL, NULL, COALESCE(p.updated_at, p.created_at), u.id, u.name
		FROM proofs p JOIN users u ON u.id = p.user_id WHERE p.task_id = ?
		ORDER BY at DESC, id DESC`, t.ID, t.ID)
	if err != nil {
		return err
	}
	defer rows.Close()
	files := []mediaFile{}
	for rows.Next() {
		var f mediaFile
		var rowID int64
		var file string
		var original *string
		if err := rows.Scan(&f.Source, &rowID, &file, &original, &f.Size, &f.Mime, &f.Width, &f.Height, &f.UploadedAt, &f.Uploader.ID, &f.Uploader.Name); err != nil {
			return err
		}
		if s.describe(c, &f, rowID, file, original); only == "" || f.Type == only {
			files = append(files, f)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return c.JSON(fiber.Map{"task": struct {
		ID   int64   `json:"id"`
		Code *string `json:"code"`
		Name string  `json:"name"`
	}{t.ID, code, t.Name}, "files": files})
}

// linkSeconds is how long a signed link lasts.
const linkSeconds = 60 * 60

func signature(key, payload string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// signedURL is a link to a media file that lasts an hour: the same HMAC of
// `id.exp` tasko-cloudflare signed.
func signedURL(key, origin, id string, now time.Time) string {
	exp := now.Unix() + linkSeconds
	return fmt.Sprintf("%s/media/files/%s?exp=%d&sig=%s", origin, id, exp, signature(key, fmt.Sprintf("%s.%d", id, exp)))
}

var mediaFileID = regexp.MustCompile(`^(attachment|proof|avatar)-[0-9]+$`)

// serveMediaFile serves a file to whoever holds a link signed above.
// Public: the signature is the permission, checked when the link was made.
func (s *server) serveMediaFile(c fiber.Ctx) error {
	id := c.Params("id")
	if !mediaFileID.MatchString(id) {
		return errNoRoute
	}
	rawExp := c.Query("exp")
	expected := signature(s.cfg.mediaURLKey, id+"."+rawExp)
	exp, err := strconv.ParseFloat(rawExp, 64)
	if !hmac.Equal([]byte(c.Query("sig")), []byte(expected)) || err != nil || !(exp > float64(time.Now().Unix())) {
		return fail(403, "This link is not valid or has expired")
	}
	source, rowID, _ := strings.Cut(id, "-")
	query := "SELECT file, drive_file_id, original_name, mime FROM attachments WHERE id = ?"
	if source == "proof" {
		query = "SELECT file, drive_file_id, original_name, NULL FROM proofs WHERE id = ?"
	}
	if source == "avatar" {
		query = "SELECT COALESCE(avatar, ''), NULL, NULL, NULL FROM users WHERE id = ?"
	}
	var file string
	var driveID, original, mimeType *string
	err = s.db.QueryRow(query, rowID).Scan(&file, &driveID, &original, &mimeType)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	missing := func() error { return fail(404, "No such file") }
	// The key comes from the database; still, it never leaves MEDIA_DIR.
	if err != nil || isLink(file) || !filepath.IsLocal(filepath.FromSlash(file)) {
		return missing()
	}
	if err := s.cacheFile(file, driveID); errors.Is(err, fs.ErrNotExist) {
		return missing()
	} else if err != nil {
		return err
	}
	path := s.mediaPath(file)
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return missing()
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	contentType := mime.TypeByExtension(filepath.Ext(file))
	if contentType == "" && mimeType != nil {
		contentType = *mimeType
	}
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	name := file[strings.LastIndex(file, "/")+1:]
	if original != nil {
		name = *original
		// An image proof is named without one; a download needs it to open.
		if ext := filepath.Ext(file); !strings.HasSuffix(strings.ToLower(name), strings.ToLower(ext)) {
			name += ext
		}
	}
	name = strings.NewReplacer(`"`, "", `\`, "", "\r", "", "\n", "").Replace(name)
	c.Set("Content-Type", contentType)
	c.Set("ETag", fmt.Sprintf(`"%x-%x"`, info.Size(), info.ModTime().UnixNano()))
	c.Set("Cache-Control", fmt.Sprintf("private, max-age=%d", max(0, int64(exp)-time.Now().Unix())))
	// Only an image or a PDF opens in the browser. Anything else downloads, so
	// an uploaded HTML page or SVG can't run scripts on the API's address.
	disposition := "attachment"
	if contentType == "application/pdf" || strings.HasPrefix(contentType, "image/") && !strings.HasPrefix(contentType, "image/svg") {
		disposition = "inline"
	}
	c.Set("X-Content-Type-Options", "nosniff")
	c.Set("Content-Disposition", fmt.Sprintf(`%s; filename="%s"`, disposition, name))
	return c.Send(body)
}
