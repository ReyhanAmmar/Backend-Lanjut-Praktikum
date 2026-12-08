//go:build integration

package integration_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"

	"api-students/app/model"
	"api-students/app/repository"
	"api-students/app/service"
	"api-students/config"
	"api-students/helper"
	"api-students/route"
)

type api struct {
	app *fiber.App
	jwt *helper.JWTManager
}

func newAPI(t *testing.T) api {
	t.Helper()

	raw, err := repository.NewRoleRepository(pool).LoadPermissions(context.Background())
	if err != nil {
		t.Fatalf("memuat permission: %v", err)
	}
	perms := helper.NewPermissionSet(raw)
	jwtManager := helper.NewJWTManager("secret-khusus-test-minimal-32-karakter", "test", time.Minute)

	courseService := service.NewCourseService(
		repository.NewCourseRepository(pool),
		repository.NewOutboxRepository(pool),
		repository.NewTxManager(pool),
	)

	app := config.NewApp(slog.New(slog.NewTextHandler(io.Discard, nil)), route.Dependencies{
		Pool:          pool,
		JWT:           jwtManager,
		Permissions:   perms,
		CourseService: courseService,
	})

	return api{app: app, jwt: jwtManager}
}

func (a api) enroll(t *testing.T, student model.Student, courseID int) (int, string) {
	t.Helper()

	token, err := a.jwt.GenerateAccess(student)
	if err != nil {
		t.Errorf("membuat token: %v", err)
		return 0, ""
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/courses/"+strconv.Itoa(courseID)+"/enroll", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := a.app.Test(req, -1)
	if err != nil {
		t.Errorf("request enroll: %v", err)
		return 0, ""
	}
	defer resp.Body.Close()

	var body struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body.Code
}

func countRows(t *testing.T, sql string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		t.Fatalf("query %q: %v", sql, err)
	}
	return n
}

func TestEnrollEndpoint_WritesOutboxOnlyOnSuccess(t *testing.T) {
	a := newAPI(t)
	course := seedCourse(t, 3, 40)
	student := seedStudent(t)

	if status, _ := a.enroll(t, student, course.ID); status != http.StatusCreated {
		t.Fatalf("pendaftaran pertama: status = %d, seharusnya 201", status)
	}

	if status, code := a.enroll(t, student, course.ID); status != http.StatusConflict || code != "ALREADY_ENROLLED" {
		t.Fatalf("pendaftaran kedua: dapat %d %s, seharusnya 409 ALREADY_ENROLLED", status, code)
	}

	events := countRows(t,
		`SELECT COUNT(*) FROM outbox WHERE (payload->>'student_id')::INT = $1 AND event_type = $2`,
		student.ID, model.EventEnrollmentCreated)
	if events != 1 {
		t.Errorf("event enrollment.created = %d, seharusnya 1 (pendaftaran yang gagal tidak boleh meninggalkan jejak)", events)
	}
}

func TestEnrollEndpoint_ConcurrentCreditLimit(t *testing.T) {
	a := newAPI(t)
	student := seedStudent(t)

	const attempts = 10
	courses := make([]model.Course, attempts)
	for i := range courses {
		courses[i] = seedCourse(t, 3, 40)
	}

	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		results = map[int]int{}
		start   = make(chan struct{})
	)

	for _, c := range courses {
		wg.Add(1)
		go func(courseID int) {
			defer wg.Done()
			<-start
			status, _ := a.enroll(t, student, courseID)
			mu.Lock()
			results[status]++
			mu.Unlock()
		}(c.ID)
	}

	close(start)
	wg.Wait()

	maxCourses := service.MaxCreditsPerSemester / 3
	if results[http.StatusCreated] != maxCourses {
		t.Errorf("berhasil = %d, seharusnya %d (hasil lengkap: %v)", results[http.StatusCreated], maxCourses, results)
	}

	enrolled := countRows(t, `SELECT COUNT(*) FROM enrollments WHERE student_id = $1`, student.ID)
	if enrolled != maxCourses {
		t.Errorf("baris enrollments = %d, seharusnya %d", enrolled, maxCourses)
	}
}

func (a api) swap(t *testing.T, student model.Student, fromCourseID, toCourseID int) (int, string) {
	t.Helper()

	token, err := a.jwt.GenerateAccess(student)
	if err != nil {
		t.Fatalf("membuat token: %v", err)
	}

	payload := `{"from_course_id":` + strconv.Itoa(fromCourseID) + `,"to_course_id":` + strconv.Itoa(toCourseID) + `}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/enrollments/swap", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := a.app.Test(req, -1)
	if err != nil {
		t.Fatalf("request swap: %v", err)
	}
	defer resp.Body.Close()

	var body struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body.Code
}

func (a api) drop(t *testing.T, student model.Student, courseID int) (int, string) {
	t.Helper()

	token, err := a.jwt.GenerateAccess(student)
	if err != nil {
		t.Fatalf("membuat token: %v", err)
	}

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/courses/"+strconv.Itoa(courseID)+"/enroll", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := a.app.Test(req, -1)
	if err != nil {
		t.Fatalf("request drop: %v", err)
	}
	defer resp.Body.Close()

	var body struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body.Code
}

func TestSwapEndpoint_DestinationFullKeepsOriginalEnrollment(t *testing.T) {
	a := newAPI(t)
	fromCourse := seedCourse(t, 3, 10)
	toCourse := seedCourse(t, 3, 1) // kuota 1 agar langsung penuh oleh mahasiswa lain

	student := seedStudent(t)
	otherStudent := seedStudent(t)

	if status, _ := a.enroll(t, student, fromCourse.ID); status != http.StatusCreated {
		t.Fatalf("enroll kelas asal: status = %d, seharusnya 201", status)
	}
	if status, _ := a.enroll(t, otherStudent, toCourse.ID); status != http.StatusCreated {
		t.Fatalf("penuhkan kelas tujuan: status = %d, seharusnya 201", status)
	}

	status, code := a.swap(t, student, fromCourse.ID, toCourse.ID)
	if status != http.StatusConflict || code != "COURSE_FULL" {
		t.Errorf("swap ke kelas penuh: dapat %d %s, seharusnya 409 COURSE_FULL", status, code)
	}

	stillEnrolled := countRows(t,
		`SELECT COUNT(*) FROM enrollments WHERE course_id = $1 AND student_id = $2`,
		fromCourse.ID, student.ID)
	if stillEnrolled != 1 {
		t.Errorf("pendaftaran di kelas asal = %d, seharusnya tetap 1", stillEnrolled)
	}

	repo := repository.NewCourseRepository(pool)
	gotFrom, err := repo.FindByID(context.Background(), fromCourse.ID)
	if err != nil {
		t.Fatalf("FindByID fromCourse: %v", err)
	}
	if gotFrom.EnrolledCount != 1 {
		t.Errorf("enrolled_count kelas asal = %d, seharusnya tetap 1", gotFrom.EnrolledCount)
	}

	gotTo, err := repo.FindByID(context.Background(), toCourse.ID)
	if err != nil {
		t.Fatalf("FindByID toCourse: %v", err)
	}
	if gotTo.EnrolledCount != 1 {
		t.Errorf("enrolled_count kelas tujuan = %d, seharusnya tetap 1", gotTo.EnrolledCount)
	}

	swappedEvents := countRows(t,
		`SELECT COUNT(*) FROM outbox WHERE (payload->>'student_id')::INT = $1 AND event_type = $2`,
		student.ID, model.EventEnrollmentSwapped)
	if swappedEvents != 0 {
		t.Errorf("event enrollment.swapped = %d, seharusnya 0", swappedEvents)
	}
}

func TestDropEndpoint_RemovesEnrollmentDecrementsCountAndWritesOutbox(t *testing.T) {
	a := newAPI(t)
	course := seedCourse(t, 3, 10)
	student := seedStudent(t)

	if status, _ := a.enroll(t, student, course.ID); status != http.StatusCreated {
		t.Fatalf("enroll awal: status = %d, seharusnya 201", status)
	}

	status, _ := a.drop(t, student, course.ID)
	if status != http.StatusNoContent {
		t.Fatalf("drop kelas: status = %d, seharusnya 204", status)
	}

	remaining := countRows(t,
		`SELECT COUNT(*) FROM enrollments WHERE course_id = $1 AND student_id = $2`,
		course.ID, student.ID)
	if remaining != 0 {
		t.Errorf("baris enrollment = %d, seharusnya 0 setelah keluar", remaining)
	}

	gotCourse, err := repository.NewCourseRepository(pool).FindByID(context.Background(), course.ID)
	if err != nil {
		t.Fatalf("FindByID course: %v", err)
	}
	if gotCourse.EnrolledCount != 0 {
		t.Errorf("enrolled_count = %d, seharusnya 0 (berkurang satu dari 1)", gotCourse.EnrolledCount)
	}

	droppedEvents := countRows(t,
		`SELECT COUNT(*) FROM outbox WHERE (payload->>'student_id')::INT = $1 AND event_type = $2`,
		student.ID, model.EventEnrollmentDropped)
	if droppedEvents != 1 {
		t.Errorf("event enrollment.dropped = %d, seharusnya tepat 1", droppedEvents)
	}
}