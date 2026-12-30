package main

// Comments on a team task, with or without files (v2-A38, 0042): POST
// /tasks/:id/comments takes JSON {"body"}, or a multipart form with `body`
// and up to ten `files`. A file is an attachments row with its comment_id, so
// Media lists it too.

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"io"
	"mime"
	"mime/multipart"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/gofiber/fiber/v3"
	"github.com/valyala/fasthttp"
)

const (
	commentMaxFiles = 10
	// commentBodyLimit fits ten files of 10 MB and the form around them.
	commentBodyLimit = commentMaxFiles*fileMaxBytes + 1<<20
)

var commentPath = regexp.MustCompile(`^/tasks/[0-9]+/comments(\?|$)`)

// commentBodySize raises the body limit for a comment's form only; every other
// request keeps newApp's. fasthttp puts a form's files past 16 MB in temporary
// files, but only when the length is known, so an unknown one isn't raised.
func commentBodySize(h *fasthttp.RequestHeader) fasthttp.RequestConfig {
	if h.IsPost() && h.ContentLength() > 0 && commentPath.Match(h.RequestURI()) &&
		strings.HasPrefix(strings.ToLower(string(h.ContentType())), "multipart/form-data") {
		return fasthttp.RequestConfig{MaxRequestBodySize: commentBodyLimit}
	}
	return fasthttp.RequestConfig{}
}

// newFile is a comment's file, checked and ready to save.
type newFile struct {
	key, name     string
	body          []byte
	mime          *string
	width, height *int
	driveID       *string
	saved         bool
}

// readComment is the text and the files of either kind of request.
func readComment(c fiber.Ctx) (string, []*multipart.FileHeader, error) {
	if !c.IsMultipart() {
		b, err := readBody(c)
		if err != nil {
			return "", nil, err
		}
		text, ok := b.str("body")
		if text = strings.TrimSpace(text); !ok || text == "" {
			return "", nil, bad("body must be a non-empty string")
		}
		return text, nil, nil
	}
	form, err := c.MultipartForm()
	if err != nil {
		return "", nil, bad("The form could not be read")
	}
	// A copy: the form's memory is used again after the request.
	text := strings.ToValidUTF8(strings.TrimSpace(strings.Join(form.Value["body"], "\n")), "�")
	// tasko-app's PHP keeps only the last of several "files", so the app sends
	// "files[]"; take both. ponytail: a form that mixes the two gets "files"
	// first, not the order sent; no client mixes them.
	files := slices.Concat(form.File["files"], form.File["files[]"])
	if text == "" && len(files) == 0 {
		return "", nil, bad("A comment needs text or a file")
	}
	if len(files) > commentMaxFiles {
		return "", nil, bad(fmt.Sprintf("A comment takes %d files at most", commentMaxFiles))
	}
	return text, files, nil
}

// readFile checks one file of the form, and shrinks it when it is an image.
func readFile(h *multipart.FileHeader) (*newFile, error) {
	name := proofName(h.Filename, "")
	if name == "proof" {
		name = "file"
	}
	if h.Size > fileMaxBytes {
		return nil, fail(413, name+": The file must be 10 MB or less")
	}
	in, err := h.Open()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	raw, err := io.ReadAll(in)
	if err != nil {
		return nil, err
	}
	ext, kept, err := discussionFile(name, raw)
	if err != nil {
		// Say which of the files it is.
		var fe *fiber.Error
		if errors.As(err, &fe) {
			return nil, fail(fe.Code, name+": "+fe.Message)
		}
		return nil, err
	}
	f := &newFile{key: ext, name: name, body: kept}
	if kind, _, err := mime.ParseMediaType(mime.TypeByExtension(ext)); err == nil {
		f.mime = &kind
	}
	// Only an image comes back as .jpg with a size to read.
	if size, _, err := image.DecodeConfig(bytes.NewReader(kept)); err == nil {
		f.name, f.width, f.height = imageTitle(name), &size.Width, &size.Height
	}
	return f, nil
}

// saveFiles saves a comment's files at once. It gives the first error, with
// the ones that did get through still marked saved, for removeFiles.
func (s *server) saveFiles(files []*newFile) error {
	errs := make([]error, len(files))
	var wg sync.WaitGroup
	for i, f := range files {
		wg.Go(func() {
			f.driveID, errs[i] = s.saveFile(f.key, f.body)
			f.saved = errs[i] == nil
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *server) removeFiles(files []*newFile) {
	var wg sync.WaitGroup
	for _, f := range files {
		if f.saved {
			wg.Go(func() { s.removeFile(f.key, f.driveID) })
		}
	}
	wg.Wait()
}

// addComment is all or nothing: every file is checked before any is saved, and
// all are saved before the comment is written.
func (s *server) addComment(c fiber.Ctx) error {
	me := viewer(c)
	t, err := s.liveTask(c)
	if err != nil {
		return err
	}
	text, uploads, err := readComment(c)
	if err != nil {
		return err
	}
	files := []*newFile{}
	for _, h := range uploads {
		f, err := readFile(h)
		if err != nil {
			return err
		}
		if f.key, err = fileKey(s.db, t, "discussion", f.key); err != nil {
			return err
		}
		files = append(files, f)
	}
	committed := false
	defer func() {
		if !committed {
			s.removeFiles(files)
		}
	}()
	if len(files) > 0 {
		if err := s.saveFiles(files); err != nil {
			return err
		}
		// Drive takes seconds; the task may be archived or its project cancelled by now.
		if t, err = s.liveTask(c); err != nil {
			return err
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec("INSERT INTO comments (task_id, user_id, comment, created_at, updated_at) VALUES (?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())", t.ID, me.ID, text)
	if err != nil {
		return err
	}
	commentID, err := res.LastInsertId()
	if err != nil {
		return err
	}
	for _, f := range files {
		if _, err := tx.Exec(`INSERT INTO attachments (task_id, user_id, comment_id, file, drive_file_id, original_name, size, mime, width, height, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, UTC_TIMESTAMP(), UTC_TIMESTAMP())`,
			t.ID, me.ID, commentID, f.key, f.driveID, f.name, len(f.body), f.mime, f.width, f.height); err != nil {
			return err
		}
	}
	if err := logActivity(tx, taskLog(me, t, t.Name, "comment.added", t.AssigneeID, struct {
		Body  string `json:"body"`
		Files int    `json:"files,omitempty"`
	}{text, len(files)})); err != nil {
		return err
	}
	var createdAt string
	if err := tx.QueryRow("SELECT created_at FROM comments WHERE id = ?", commentID).Scan(&createdAt); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	out := commentOut{Author: person{me.ID, me.Name, s.avatarURL(c, me.ID, me.Avatar)}, Body: text, CreatedAt: iso(&createdAt), Files: []mediaFile{}}
	if len(files) > 0 {
		sent, err := s.commentFiles(c, "a.comment_id = ?", commentID)
		if err != nil {
			return err
		}
		out.Files = sent[commentID]
	}
	return c.Status(201).JSON(out)
}

// commentFiles is the files of the comments that match where, by comment, in
// the order they were sent.
func (s *server) commentFiles(c fiber.Ctx, where string, arg int64) (map[int64][]mediaFile, error) {
	rows, err := s.db.Query(`SELECT a.comment_id, a.id, a.file, a.original_name, a.size, a.mime, a.width, a.height,
			COALESCE(a.updated_at, a.created_at), u.id, u.name
		FROM attachments a JOIN users u ON u.id = a.user_id WHERE a.comment_id IS NOT NULL AND `+where+` ORDER BY a.id`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	files := map[int64][]mediaFile{}
	for rows.Next() {
		f := mediaFile{Source: "attachment"}
		var commentID, id int64
		var file string
		var original *string
		if err := rows.Scan(&commentID, &id, &file, &original, &f.Size, &f.Mime, &f.Width, &f.Height, &f.UploadedAt, &f.Uploader.ID, &f.Uploader.Name); err != nil {
			return nil, err
		}
		s.describe(c, &f, id, file, original)
		files[commentID] = append(files[commentID], f)
	}
	return files, rows.Err()
}
