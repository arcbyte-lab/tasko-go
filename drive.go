package main

// Where uploaded proofs and discussion files live (v2-A36, 0042): Google
// Drive keeps them, and MEDIA_DIR is a cache in front of it. Without the
// Drive settings MEDIA_DIR is all there is, as for tests and local runs.
// Nothing is shared publicly: the app opens a file by the link media.go signs.

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"google.golang.org/api/drive/v3"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

// driveTime is the most one save, open or removal may spend on Drive.
const driveTime = 60 * time.Second

// folderFresh is how long a folder counts as checked. Short, as a file put in
// one trashed since then is lost with it.
const folderFresh = 3 * time.Second

const driveFolder = "application/vnd.google-apps.folder"

// driveStore is a Shared Drive, or a folder in it, reached as a service
// account. It must be a Shared Drive: a service account has no storage of
// its own.
type driveStore struct {
	srv  *drive.Service
	root string
	// folders holds the ID of each folder path already found or made. The
	// lock also keeps two uploads from making the same folder twice.
	// ponytail: one process; two servers would need a lock they share.
	mu      sync.Mutex
	folders map[string]string
	// lastDir was checked at lastTime: a comment's files come together, to one
	// folder, and one check does for them all.
	lastDir  string
	lastTime time.Time
}

// newDriveStore connects to Drive, or gives nil when neither setting is there.
func newDriveStore(credentials, root string, opts ...option.ClientOption) (*driveStore, error) {
	if credentials == "" && root == "" {
		return nil, nil
	}
	if credentials == "" || root == "" {
		return nil, errors.New("GOOGLE_DRIVE_CREDENTIALS and GOOGLE_DRIVE_FOLDER_ID go together: set both, or neither to keep files on disk only")
	}
	if len(opts) == 0 {
		opts = []option.ClientOption{option.WithAuthCredentialsFile(option.ServiceAccount, credentials), option.WithScopes(drive.DriveScope)}
	}
	srv, err := drive.NewService(context.Background(), opts...)
	if err != nil {
		return nil, fmt.Errorf("Google Drive, from %s: %w", credentials, err)
	}
	return &driveStore{srv: srv, root: root, folders: map[string]string{}}, nil
}

var errRootGone = errors.New("the folder in GOOGLE_DRIVE_FOLDER_ID is not there, is in the trash, or is not shared with the service account")

// checkRoot asks Drive for the root, so a wrong GOOGLE_DRIVE_FOLDER_ID stops
// the server at startup instead of failing the first upload. Any other failure
// is only logged: the API must still start while Google can't be reached.
func (d *driveStore) checkRoot() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	gone, err := d.firstGone(ctx, []string{d.root})
	if err != nil {
		log.Printf("Drive: could not be checked, uploads may fail: %v", err)
	} else if gone == 0 {
		return errRootGone
	}
	return nil
}

// folder is the ID of a folder path under the root, made where it is missing.
func (d *driveStore) folder(ctx context.Context, dir string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if id, ok := d.folders[dir]; ok && dir == d.lastDir && time.Since(d.lastTime) < folderFresh {
		return id, nil
	}
	names := strings.Split(dir, "/")
	known := []string{d.root}
	for i := range names {
		id, ok := d.folders[strings.Join(names[:i+1], "/")]
		if !ok {
			break
		}
		known = append(known, id)
	}
	gone, err := d.firstGone(ctx, known)
	if err != nil {
		return "", err
	}
	if gone == 0 {
		return "", errRootGone
	}
	if gone > 0 {
		clear(d.folders)
		known = known[:1]
	}
	for i := len(known) - 1; i < len(names); i++ {
		id, err := d.findOrMake(ctx, names[i], known[i])
		if err != nil {
			return "", err
		}
		d.folders[strings.Join(names[:i+1], "/")] = id
		known = append(known, id)
	}
	d.lastDir, d.lastTime = dir, time.Now()
	return known[len(names)], nil
}

// firstGone is the first of these folders that someone trashed or deleted, or
// -1. Drive takes an upload into a trashed folder without a word and empties
// the trash after 30 days, and a trashed parent shows only on the parent
// itself, so each one is asked, all at once.
func (d *driveStore) firstGone(ctx context.Context, ids []string) (int, error) {
	gone, errs := make([]bool, len(ids)), make([]error, len(ids))
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Go(func() {
			f, err := d.srv.Files.Get(id).Fields("trashed").SupportsAllDrives(true).Context(ctx).Do()
			if driveMissing(err) {
				gone[i] = true
			} else if errs[i] = err; err == nil {
				gone[i] = f.Trashed
			}
		})
	}
	wg.Wait()
	return slices.Index(gone, true), errors.Join(errs...)
}

func (d *driveStore) findOrMake(ctx context.Context, name, parent string) (string, error) {
	// Names come from slugOf, so there is no quote to escape.
	found, err := d.srv.Files.List().
		Q(fmt.Sprintf("name = '%s' and '%s' in parents and mimeType = '%s' and trashed = false", name, parent, driveFolder)).
		OrderBy("createdTime").PageSize(1).Fields("files(id)").
		SupportsAllDrives(true).IncludeItemsFromAllDrives(true).Context(ctx).Do()
	if err != nil {
		return "", err
	}
	if len(found.Files) > 0 {
		return found.Files[0].Id, nil
	}
	made, err := d.srv.Files.Create(&drive.File{Name: name, MimeType: driveFolder, Parents: []string{parent}}).
		Fields("id").SupportsAllDrives(true).Context(ctx).Do()
	if err != nil {
		return "", err
	}
	return made.Id, nil
}

// upload puts a file at key, a path under the root, and gives its Drive ID.
func (d *driveStore) upload(ctx context.Context, key string, body []byte) (string, error) {
	parent, err := d.folder(ctx, path.Dir(key))
	if err != nil {
		return "", err
	}
	kind := mime.TypeByExtension(path.Ext(key))
	if kind == "" {
		kind = "application/octet-stream"
	}
	file, err := d.srv.Files.Create(&drive.File{Name: path.Base(key), Parents: []string{parent}}).
		Media(bytes.NewReader(body), googleapi.ContentType(kind)).
		Fields("id").SupportsAllDrives(true).Context(ctx).Do()
	if err != nil {
		return "", err
	}
	return file.Id, nil
}

// driveMissing: Drive has no such file, or this account can't see it.
func driveMissing(err error) bool {
	var ge *googleapi.Error
	return errors.As(err, &ge) && ge.Code == http.StatusNotFound
}

func (s *server) mediaPath(key string) string {
	return filepath.Join(s.cfg.mediaDir, filepath.FromSlash(key))
}

// writeMedia puts a file under MEDIA_DIR whole: it gets its name only once
// all of it is written, so a reader never sees half a file.
func (s *server) writeMedia(key string, body io.Reader) error {
	to := s.mediaPath(key)
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(to), ".part-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = io.Copy(tmp, body)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), to)
}

// saveFile keeps an uploaded file and gives its Drive ID, nil without Drive.
// If Drive doesn't take it nothing is kept, and the answer is 503.
func (s *server) saveFile(key string, body []byte) (*string, error) {
	if err := s.writeMedia(key, bytes.NewReader(body)); err != nil {
		return nil, err
	}
	if s.drive == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), driveTime)
	defer cancel()
	id, err := s.drive.upload(ctx, key, body)
	if err != nil {
		os.Remove(s.mediaPath(key))
		log.Printf("Drive: saving %s: %v", key, err)
		return nil, fail(503, "The file could not be saved. Try again")
	}
	return &id, nil
}

// cacheFile makes sure a kept file is under MEDIA_DIR, fetching it from Drive
// when it is not. fs.ErrNotExist means it is in neither.
func (s *server) cacheFile(key string, driveID *string) error {
	_, err := os.Stat(s.mediaPath(key))
	if !errors.Is(err, fs.ErrNotExist) || driveID == nil || s.drive == nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), driveTime)
	defer cancel()
	res, err := s.drive.srv.Files.Get(*driveID).SupportsAllDrives(true).Context(ctx).Download()
	if driveMissing(err) {
		return fs.ErrNotExist
	}
	if err == nil {
		defer res.Body.Close()
		err = s.writeMedia(key, res.Body)
		// Two people opened it at once, and Windows won't replace a file being read.
		if _, there := os.Stat(s.mediaPath(key)); there == nil {
			err = nil
		}
	}
	if err != nil {
		log.Printf("Drive: opening %s: %v", key, err)
		return fail(503, "The file could not be opened. Try again")
	}
	return nil
}

// removeFile takes back a file that no row points to: off the disk, and into
// Drive's trash (deleting it for good needs the Manager role). It only logs a
// failure, as what is left behind is a stray file.
func (s *server) removeFile(key string, driveID *string) {
	os.Remove(s.mediaPath(key))
	if driveID == nil || s.drive == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), driveTime)
	defer cancel()
	if _, err := s.drive.srv.Files.Update(*driveID, &drive.File{Trashed: true}).Fields("id").SupportsAllDrives(true).Context(ctx).Do(); err != nil {
		log.Printf("Drive: removing %s (%s): %v", key, *driveID, err)
	}
}

// fileKey is where a task's new file goes, in the folders tasko-app uses.
// place is "proofs" or "discussion". The name is random; the row keeps the
// real one. At most 210 characters, and the column holds 255.
func fileKey(db *sql.DB, t *teamTaskRow, place, ext string) (string, error) {
	kind, id := t.tab()
	query := "SELECT d.slug, t.code FROM tasks t JOIN divisions d ON d.id = t.division_id WHERE t.id = ?"
	if kind == "project" {
		query = "SELECT p.name, t.code FROM tasks t JOIN projects p ON p.id = t.project_id WHERE t.id = ?"
	}
	var name, code string
	if err := db.QueryRow(query, t.ID).Scan(&name, &code); err != nil {
		return "", err
	}
	return fmt.Sprintf("Tasko App/%ss/%s/tasks/%s/%s/%s%s", kind,
		slugOf(name, fmt.Sprintf("%s-%d", kind, id)), slugOf(code, fmt.Sprintf("task-%d", t.ID)), place, strings.ToLower(rand.Text()), ext), nil
}

// slugOf is a name as a folder: a-z, 0-9 and single dashes, 60 at most. With
// nothing left, or a name Windows keeps for itself ("con"), it is fallback.
func slugOf(name, fallback string) string {
	words := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	})
	slug := strings.Join(words, "-")
	slug = strings.Trim(slug[:min(len(slug), 60)], "-")
	if !filepath.IsLocal(slug) {
		return fallback
	}
	return slug
}
