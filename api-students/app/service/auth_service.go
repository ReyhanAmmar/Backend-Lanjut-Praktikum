package service

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gofiber/fiber/v2"

	"api-students/app/model"
	"api-students/app/repository"
	"api-students/helper"
)

const refreshTokenBytes = 32

type AuthService struct {
	students   repository.StudentRepository
	tokens     repository.TokenRepository
	jwt        *helper.JWTManager
	perms      *helper.PermissionSet
	refreshTTL time.Duration
}

func NewAuthService(
	students repository.StudentRepository,
	tokens repository.TokenRepository,
	jwtManager *helper.JWTManager,
	perms *helper.PermissionSet,
	refreshTTL time.Duration,
) *AuthService {
	return &AuthService{
		students:   students,
		tokens:     tokens,
		jwt:        jwtManager,
		perms:      perms,
		refreshTTL: refreshTTL,
	}
}

// Register godoc
//
// @Summary Mendaftarkan akun baru
// @Description Role akun baru selalu "user". Password minimal 8 karakter dan memuat huruf serta angka.
// @Tags auth
// @Accept json
// @Produce json
// @Param body body model.RegisterRequest true "Data akun baru"
// @Success 201 {object} model.WebResponse{data=model.Student}
// @Failure 400 {object} model.ErrorResponse "Body bukan JSON yang valid"
// @Failure 409 {object} model.ErrorResponse "NIM sudah dipakai"
// @Failure 422 {object} model.ErrorResponse "Validasi gagal; detail per field ada di fields"
// @Router /auth/register [post]
func (s *AuthService) Register(c *fiber.Ctx) error {
	ctx, cancel := helper.RequestContext(c)
	defer cancel()

	var req model.RegisterRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.BadRequest("body harus berupa JSON yang valid")
	}

	req.NIM = strings.TrimSpace(req.NIM)
	req.Name = strings.TrimSpace(req.Name)

	if errs := helper.ValidateStruct(req); errs != nil {
		return helper.Validation(errs)
	}

	hashed, err := helper.HashPassword(req.Password)
	if err != nil {
		return helper.Internal(err)
	}

	created, err := s.students.Create(ctx, model.Student{
		NIM:      req.NIM,
		Name:     req.Name,
		Grade:    req.Grade,
		Password: hashed,
		Role:     "user",
		IsActive: true,
	})
	if err != nil {
		if errors.Is(err, repository.ErrDuplicate) {
			return helper.Conflict("NIM sudah dipakai")
		}
		return helper.Internal(err)
	}

	return helper.Created(c, "pendaftaran berhasil", created,
		"/api/v1/students/"+strconv.Itoa(created.ID))
}

// Login godoc
//
// @Summary Login dan mendapatkan pasangan token
// @Description Dibatasi 5 kali gagal per menit per IP.
// @Tags auth
// @Accept json
// @Produce json
// @Param body body model.LoginRequest true "NIM dan password"
// @Success 200 {object} model.WebResponse{data=model.TokenPair}
// @Failure 401 {object} model.ErrorResponse "NIM atau password salah"
// @Failure 429 {object} model.ErrorResponse "Terlalu banyak percobaan login"
// @Router /auth/login [post]
func (s *AuthService) Login(c *fiber.Ctx) error {
	ctx, cancel := helper.RequestContext(c)
	defer cancel()

	var req model.LoginRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.BadRequest("body harus berupa JSON yang valid")
	}

	if errs := ValidateLogin(req); len(errs) > 0 {
		return helper.Validation(errs)
	}

	student, err := s.students.FindByNIM(ctx, strings.TrimSpace(req.NIM))
	if err != nil {
		helper.VerifyDummyPassword(req.Password)
		return helper.Unauthorized("NIM atau password salah")
	}

	if !helper.VerifyPassword(student.Password, req.Password) {
		return helper.Unauthorized("NIM atau password salah")
	}

	if !student.IsActive {
		return helper.Forbidden("akun dinonaktifkan")
	}

	pair, err := s.issueTokenPair(ctx, student)
	if err != nil {
		return helper.Internal(err)
	}

	return helper.Success(c, fiber.StatusOK, "login berhasil", pair)
}

// Refresh godoc
//
// @Summary Menukar refresh token dengan pasangan token baru
// @Description Refresh token lama langsung dicabut (rotation).
// @Tags auth
// @Accept json
// @Produce json
// @Param body body model.RefreshRequest true "Refresh token"
// @Success 200 {object} model.WebResponse{data=model.TokenPair}
// @Failure 401 {object} model.ErrorResponse "Refresh token tidak valid, kedaluwarsa, atau sudah dicabut"
// @Router /auth/refresh [post]
func (s *AuthService) Refresh(c *fiber.Ctx) error {
	ctx, cancel := helper.RequestContext(c)
	defer cancel()

	var req model.RefreshRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.BadRequest("body harus berupa JSON yang valid")
	}

	if strings.TrimSpace(req.RefreshToken) == "" {
		return helper.BadRequest("refresh_token wajib diisi")
	}

	hash := helper.SHA256Hex(req.RefreshToken)

	stored, err := s.tokens.FindActive(ctx, hash)
	if err != nil {
		return helper.Unauthorized("refresh token tidak valid atau sudah kedaluwarsa")
	}

	student, err := s.students.FindByID(ctx, stored.StudentID)
	if err != nil || !student.IsActive {
		return helper.Unauthorized("akun tidak dapat dipakai")
	}

	if err := s.tokens.Revoke(ctx, hash); err != nil {
		return helper.Internal(err)
	}

	pair, err := s.issueTokenPair(ctx, student)
	if err != nil {
		return helper.Internal(err)
	}

	return helper.Success(c, fiber.StatusOK, "token berhasil diperbarui", pair)
}

// Logout godoc
//
// @Summary Logout dan mencabut refresh token
// @Description Mencabut refresh token bila dikirim di dalam body.
// @Tags auth
// @Accept json
// @Produce json
// @Param body body model.RefreshRequest true "Refresh token yang akan dicabut"
// @Success 200 {object} model.WebResponse
// @Failure 400 {object} model.ErrorResponse "Body bukan JSON yang valid"
// @Router /auth/logout [post]
func (s *AuthService) Logout(c *fiber.Ctx) error {
	ctx, cancel := helper.RequestContext(c)
	defer cancel()

	var req model.RefreshRequest
	if err := c.BodyParser(&req); err != nil {
		return helper.BadRequest("body harus berupa JSON yang valid")
	}

	if strings.TrimSpace(req.RefreshToken) != "" {
		_ = s.tokens.Revoke(ctx, helper.SHA256Hex(req.RefreshToken))
	}

	return helper.Success(c, fiber.StatusOK, "logout berhasil", nil)
}

// Me godoc
//
// @Summary Profil mahasiswa yang sedang login beserta daftar permission
// @Tags auth
// @Produce json
// @Success 200 {object} model.WebResponse{data=model.MeResponse}
// @Failure 401 {object} model.ErrorResponse
// @Security BearerAuth
// @Router /auth/me [get]
func (s *AuthService) Me(c *fiber.Ctx) error {
	ctx, cancel := helper.RequestContext(c)
	defer cancel()

	authStudent, ok := helper.CurrentStudent(c)
	if !ok {
		return helper.Unauthorized("belum terautentikasi")
	}

	student, err := s.students.FindByID(ctx, authStudent.StudentID)
	if err != nil {
		return helper.Unauthorized("student tidak ditemukan")
	}

	return helper.Success(c, fiber.StatusOK, "profil berhasil diambil", model.MeResponse{
		Student:     student,
		Permissions: s.perms.PermissionsOf(student.Role),
	})
}

func (s *AuthService) issueTokenPair(
	ctx context.Context, student model.Student,
) (model.TokenPair, error) {
	accessToken, err := s.jwt.GenerateAccess(student)
	if err != nil {
		return model.TokenPair{}, err
	}

	refreshToken, err := helper.RandomToken(refreshTokenBytes)
	if err != nil {
		return model.TokenPair{}, err
	}

	err = s.tokens.Save(ctx, model.RefreshToken{
		StudentID: student.ID,
		TokenHash: helper.SHA256Hex(refreshToken),
		ExpiresAt: time.Now().Add(s.refreshTTL),
	})
	if err != nil {
		return model.TokenPair{}, err
	}

	return model.TokenPair{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		TokenType:    "Bearer",
		ExpiresIn:    int(s.jwt.AccessTTL().Seconds()),
	}, nil
}
