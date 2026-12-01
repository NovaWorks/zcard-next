package identity

// StoreUserService 用户中心（ 前置）：注册/登录/Me（user realm JWT）。
// 归因链：invite_code=<user_id> → l1=邀请人 l2=邀请人.l1 l3=邀请人.l2（环状拒绝）。

import (
	"context"
	"encoding/json"
	stdErrors "errors"
	"fmt"
	"strings"

	storefrontv1 "github.com/NovaWorks/zcard-next/server/api/storefront/v1"
	"github.com/NovaWorks/zcard-next/server/internal/data"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/memberlevel"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/resellerprofile"
	"github.com/NovaWorks/zcard-next/server/internal/data/ent/user"
	"github.com/NovaWorks/zcard-next/server/internal/mods/captcha"
	"github.com/NovaWorks/zcard-next/server/internal/platform/authn"
	"github.com/NovaWorks/zcard-next/server/internal/platform/crypto"
	"github.com/NovaWorks/zcard-next/server/internal/platform/db"
	"github.com/NovaWorks/zcard-next/server/internal/platform/events"
	"github.com/NovaWorks/zcard-next/server/internal/platform/tenancy"

	"github.com/go-kratos/kratos/v3/errors"
	"google.golang.org/protobuf/types/known/emptypb"
)

// stdErr 便捷别名（本文件 stdErrors 与 kratos errors 双包共存）

// StoreUserService 用户中心服务。
type StoreUserService struct {
	storefrontv1.UnimplementedStoreUserServiceServer
	repo    *UserRepo
	signer  *authn.Signer
	data    *data.Data
	pwd     *PasswordService      // 自服务（找回/改密/改资料）
	regCode *RegisterCodeService  // 注册验证码（email/phone 通道）
	regCfg  *RegisterCodeSettings // security 组注册开关/方式
	captcha *captcha.Service      // 图形验证码（scene: login/register/reset）
}

// NewStoreUserService 构造。
func NewStoreUserService(repo *UserRepo, signer *authn.Signer, d *data.Data, pwd *PasswordService, regCode *RegisterCodeService, regCfg *RegisterCodeSettings, cap *captcha.Service) *StoreUserService {
	return &StoreUserService{repo: repo, signer: signer, data: d, pwd: pwd, regCode: regCode, regCfg: regCfg, captcha: cap}
}

// UserRepo 用户仓储。
type UserRepo struct{ data *data.Data }

// NewUserRepo 构造。
func NewUserRepo(d *data.Data) *UserRepo { return &UserRepo{data: d} }

// Username 按 ID 取用户名（port.UserReader 实现；audit 安全日志主体富化用）。
func (r *UserRepo) Username(ctx context.Context, id uint64) (string, error) {
	u, err := data.Client(ctx, r.data).User.Get(ctx, id)
	if err != nil {
		return "", err
	}
	return u.Username, nil
}

// RegisterInput 注册入参。
type RegisterInput struct {
	Username   string
	Password   string
	Email      string
	Phone      string
	InviteCode string
}

// Register 注册（归因链写入；username 唯一）。
func (r *UserRepo) Register(ctx context.Context, in RegisterInput) (*ent.User, error) {
	if len(in.Username) < 3 || len(in.Username) > 30 {
		return nil, stdErrors.New("identity.USERNAME_INVALID: 3-30 字符")
	}
	if len(in.Password) < 6 {
		return nil, stdErrors.New("identity.PASSWORD_TOO_SHORT: 至少 6 位")
	}
	hash, err := crypto.HashPassword(in.Password)
	if err != nil {
		return nil, err
	}
	// 注册、邀请链和获赠资格同事务写入。唯一冲突在完整回滚后重试，兼容 PostgreSQL。
	var result *ent.User
	for attempt := 0; attempt < 2; attempt++ {
		err = data.Tx(ctx, r.data, func(ctx context.Context) error {
			c := data.Client(ctx, r.data)
			var l1, l2, l3, granted uint64
			if strings.TrimSpace(in.InviteCode) != "" {
				inviter, e := r.ResolvePromoCodeChecked(ctx, in.InviteCode)
				if e != nil {
					return e
				}
				if inviter == nil {
					return errors.BadRequest("identity.INVITER_NOT_FOUND", "推荐码无效，请检查或清空后重试")
				}
				// 锁顺序与后台配置一致：等级 → 推荐人；拿锁后使用当前读重新校验配置。
				expectedLevel := inviter.InviteLevelID
				if expectedLevel > 0 {
					// MySQL changed-row counts cannot establish existence for a no-op update.
					if r.data.Dialect == db.SQLite {
						if _, e := c.MemberLevel.Update().Where(memberlevel.ID(expectedLevel)).AddSort(0).Save(ctx); e != nil {
							return e
						}
					}
					lq := c.MemberLevel.Query().Where(memberlevel.ID(expectedLevel), memberlevel.Enabled(true))
					if r.data.Dialect != db.SQLite {
						lq = lq.ForUpdate()
					}
					if _, e := lq.Only(ctx); e != nil {
						if !ent.IsNotFound(e) {
							return e
						}
						return errors.BadRequest("identity.INVITE_LEVEL_INVALID", "推荐赠送等级已失效，请联系管理员")
					}
				}
				if r.data.Dialect == db.SQLite {
					if _, e := c.User.UpdateOneID(inviter.ID).AddInviteLevelID(0).Save(ctx); e != nil {
						return e
					}
				}
				q := c.User.Query().Where(user.ID(inviter.ID))
				if r.data.Dialect != db.SQLite {
					q = q.ForUpdate()
				}
				inviter, e = q.Only(ctx)
				if e != nil {
					return e
				}
				if inviter.Status != user.StatusActive {
					return errors.BadRequest("identity.INVITER_UNAVAILABLE", "推荐人已停用，请清空推荐码后重试")
				}
				if inviter.InviteLevelID != expectedLevel {
					return errors.Conflict("identity.INVITE_CHANGED", "推荐权益已调整，请刷新后重试")
				}
				l1, l2, l3, granted = inviter.ID, inviter.InviteL1, inviter.InviteL2, expectedLevel
			}
			create := c.User.Create().SetUsername(in.Username).SetPasswordHash(hash).
				SetStatus(user.StatusActive).SetInviteL1(l1).SetInviteL2(l2).SetInviteL3(l3).
				SetReferralLevelID(granted).SetPromoCode(genPromoCode())
			if in.Email != "" {
				create.SetEmail(in.Email)
			}
			if in.Phone != "" {
				create.SetPhone(in.Phone)
			}
			u, e := create.Save(ctx)
			if e != nil {
				return e
			}
			if granted > 0 {
				e = c.AuditLog.Create().SetOperatorType("system").SetOperatorID(0).
					SetAction("REGISTER").SetRoute("/api/v1/storefront/user/register").
					SetAfter(map[string]any{"user_id": u.ID, "inviter_id": l1, "referral_level_id": granted}).Exec(ctx)
				if e != nil {
					return e
				}
			}
			payload, _ := json.Marshal(map[string]any{
				"user_id": u.ID, "username": u.Username, "email": u.Email,
				"subsite_id": tenancy.FromContext(ctx).SubsiteID,
			})
			if e := data.NewOutboxWriter(r.data).Write(ctx, "identity", events.UserRegistered,
				fmt.Sprint(u.ID), fmt.Sprintf("user:%d:registered", u.ID), payload); e != nil {
				return e
			}
			result = u
			return nil
		})
		if !ent.IsConstraintError(err) {
			return result, err
		}
	}
	return nil, errors.BadRequest("identity.USERNAME_TAKEN", "用户名、邮箱或手机号已被注册")
}

// FindByUsername 按用户名查。
func (r *UserRepo) FindByUsername(ctx context.Context, username string) (*ent.User, error) {
	u, err := data.Client(ctx, r.data).User.Query().
		Where(user.Username(username)).Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, stdErrors.New("identity.BAD_CREDENTIALS")
		}
		return nil, err
	}
	return u, nil
}

// FindByLoginIdentifier 登录混输（用户名/邮箱/手机号三标识一次查询——
// acg-faka 同款体验：单输入框自动识别）。唯一索引三选一，无歧义。
func (r *UserRepo) FindByLoginIdentifier(ctx context.Context, identifier string) (*ent.User, error) {
	u, err := data.Client(ctx, r.data).User.Query().
		Where(
			user.Or(
				user.Username(identifier),
				user.Email(identifier),
				user.Phone(identifier),
			),
		).Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, stdErrors.New("identity.BAD_CREDENTIALS")
		}
		return nil, err
	}
	return u, nil
}

// Register API（security.register_method 驱动：username=免验证 / email=邮箱码 / phone=短信码）。
func (s *StoreUserService) Register(ctx context.Context, req *storefrontv1.RegisterRequest) (*storefrontv1.RegisterReply, error) {
	// 图形验证码（captcha_register 开启时前置）
	if s.captcha != nil {
		if err := s.captcha.VerifyScene(ctx, captcha.SceneRegister, req.GetCaptchaId(), req.GetCaptchaCode()); err != nil {
			return nil, err
		}
	}
	// 注册开关（security.register_enabled）
	if s.regCfg != nil && !s.regCfg.RegisterEnabled(ctx) {
		return nil, stdErrors.New("identity.REGISTER_DISABLED: 站点暂未开放注册")
	}
	// 注册方式（多选）：email/phone 通道启用时对应目标必填 + 验码（一次性）
	if s.regCfg != nil {
		if s.regCfg.MethodEnabled(ctx, "email") {
			if req.GetEmail() == "" {
				return nil, stdErrors.New("identity.EMAIL_REQUIRED: 请填写邮箱并完成验证")
			}
			if err := s.regCode.VerifyRegisterCode(ctx, req.GetEmail(), req.GetCode(), "email"); err != nil {
				return nil, err
			}
		}
		if s.regCfg.MethodEnabled(ctx, "phone") {
			if req.GetPhone() == "" {
				return nil, stdErrors.New("identity.PHONE_REQUIRED: 请填写手机号并完成验证")
			}
			if err := s.regCode.VerifyRegisterCode(ctx, req.GetPhone(), req.GetCode(), "phone"); err != nil {
				return nil, err
			}
		}
	}
	u, err := s.repo.Register(ctx, RegisterInput{
		Username: req.GetUsername(), Password: req.GetPassword(),
		Email: req.GetEmail(), Phone: req.GetPhone(), InviteCode: req.GetInviteCode(),
	})
	if err != nil {
		return nil, err
	}
	token, exp, err := s.signer.Issue(authn.RealmUser, u.ID, u.Username, 0)
	if err != nil {
		return nil, err
	}
	return &storefrontv1.RegisterReply{UserId: u.ID, Token: token, ExpiresAt: exp.Unix(), PromoCode: u.PromoCode}, nil
}

// SendRegisterCode API（发码：60s 冷却 + 已注册拒绝 + 通道格式校验）。
func (s *StoreUserService) SendRegisterCode(ctx context.Context, req *storefrontv1.SendRegisterCodeRequest) (*storefrontv1.SendRegisterCodeReply, error) {
	// 图形验证码（captcha_register 场景——发码前防机器人，acg-faka 同款纪律）
	if s.captcha != nil {
		if err := s.captcha.VerifyScene(ctx, captcha.SceneRegister, req.GetCaptchaId(), req.GetCaptchaCode()); err != nil {
			return nil, err
		}
	}
	if err := s.regCode.SendRegisterCode(ctx, req.GetTarget(), req.GetChannel()); err != nil {
		return nil, err
	}
	return &storefrontv1.SendRegisterCodeReply{}, nil
}

// mapStoreAuthErr storefront 认证错误映射（登录/找回密码/改密）：
// 普通 error → kratos 带状态码与中文 message（前端直接展示 message）。
func mapStoreAuthErr(err error) error {
	msg := err.Error()
	switch {
	case msg == "identity.BAD_CREDENTIALS":
		return errors.Unauthorized("identity.BAD_CREDENTIALS", "用户名或密码错误")
	case msg == "identity.USER_DISABLED":
		return errors.Forbidden("identity.USER_DISABLED", "账号已被禁用，请联系管理员")
	case msg == "identity.USERNAME_TAKEN":
		return errors.BadRequest("identity.USERNAME_TAKEN", "用户名已被注册")
	case msg == "identity.PASSWORD_TOO_SHORT" || strings.HasPrefix(msg, "identity.PASSWORD_TOO_SHORT"):
		return errors.BadRequest("identity.PASSWORD_TOO_SHORT", "密码至少 6 位")
	case msg == "identity.UNAUTHORIZED" || msg == "identity.SESSION_INVALID":
		return errors.Unauthorized("identity.UNAUTHORIZED", "登录状态已失效，请重新登录")
	case msg == "identity.USER_NOT_FOUND":
		return errors.NotFound("identity.USER_NOT_FOUND", "账号不存在")
	case msg == "identity.RESET_CODE_INVALID" || msg == "identity.CODE_INVALID":
		return errors.BadRequest("identity.CODE_INVALID", "验证码错误或已过期")
	default:
		// 已是 kratos errors（验证码等）原样透传
		if se, ok := err.(*errors.Error); ok {
			return se
		}
		return errors.InternalServer("identity.FAILED", msg)
	}
}

// Login API（username 字段混输：用户名/邮箱/手机号）。
func (s *StoreUserService) Login(ctx context.Context, req *storefrontv1.LoginRequest) (*storefrontv1.LoginReply, error) {
	// 图形验证码（captcha_login 开启时前置；未启用直接放行）
	if s.captcha != nil {
		if err := s.captcha.VerifyScene(ctx, captcha.SceneLogin, req.GetCaptchaId(), req.GetCaptchaCode()); err != nil {
			return nil, mapStoreAuthErr(err)
		}
	}
	u, err := s.repo.FindByLoginIdentifier(ctx, req.GetUsername())
	if err != nil {
		return nil, mapStoreAuthErr(err)
	}
	if !crypto.VerifyPassword(u.PasswordHash, req.GetPassword()) {
		return nil, mapStoreAuthErr(stdErrors.New("identity.BAD_CREDENTIALS"))
	}
	if string(u.Status) != "active" {
		return nil, mapStoreAuthErr(stdErrors.New("identity.USER_DISABLED"))
	}
	token, exp, err := s.signer.Issue(authn.RealmUser, u.ID, u.Username, 0)
	if err != nil {
		return nil, mapStoreAuthErr(err)
	}
	return &storefrontv1.LoginReply{
		AccessToken: token, TokenType: "Bearer", ExpiresAt: exp.Unix(),
	}, nil
}

// Me API（登录态；推广码懒生成——存量用户首次访问即补）。
func (s *StoreUserService) Me(ctx context.Context, _ *emptypb.Empty) (*storefrontv1.MeReply, error) {
	claims := ClaimsFromContext(ctx)
	if claims == nil {
		return nil, stdErrors.New("identity.UNAUTHORIZED")
	}
	u, err := data.Client(ctx, s.data).User.Get(ctx, claims.Subject)
	if err != nil {
		return nil, stdErrors.New("identity.UNAUTHORIZED")
	}
	promoCode := u.PromoCode
	if promoCode == "" {
		promoCode = s.repo.EnsurePromoCode(ctx, u.ID)
	}
	reply := &storefrontv1.MeReply{
		UserId: u.ID, Username: u.Username, Email: u.Email,
		CreatedAt: u.CreatedAt.Unix(), PromoCode: promoCode,
	}
	// 分站主身份（approved）
	if p, err := data.Client(ctx, s.data).ResellerProfile.Query().
		Where(resellerprofile.UserID(u.ID), resellerprofile.StatusEQ(resellerprofile.StatusApproved)).
		Only(ctx); err == nil {
		reply.IsReseller = true
		reply.ResellerProfileId = p.ID
	}
	return reply, nil
}

// ── 自服务 API（薄 transport：委托 PasswordService）──────────

// ForgotPassword 发送找回密码验证码（防枚举：任何输入都成功）。
func (s *StoreUserService) ForgotPassword(ctx context.Context, req *storefrontv1.ForgotPasswordRequest) (*storefrontv1.ForgotPasswordReply, error) {
	// 图形验证码（captcha_reset 开启时前置——发码前防爆破）
	if s.captcha != nil {
		if err := s.captcha.VerifyScene(ctx, captcha.SceneReset, req.GetCaptchaId(), req.GetCaptchaCode()); err != nil {
			return nil, err
		}
	}
	if err := s.pwd.ForgotPassword(ctx, req.GetEmail()); err != nil {
		return nil, mapStoreAuthErr(err)
	}
	return &storefrontv1.ForgotPasswordReply{}, nil
}

// ResetPassword 验码重置（一次性；吊销 session；重置即登录）。
func (s *StoreUserService) ResetPassword(ctx context.Context, req *storefrontv1.ResetPasswordRequest) (*storefrontv1.ResetPasswordReply, error) {
	u, err := s.pwd.ResetPassword(ctx, req.GetEmail(), req.GetCode(), req.GetNewPassword())
	if err != nil {
		return nil, mapStoreAuthErr(err)
	}
	token, exp, err := s.signer.Issue(authn.RealmUser, u.ID, u.Username, 0)
	if err != nil {
		return nil, err
	}
	return &storefrontv1.ResetPasswordReply{Token: token, ExpiresAt: exp.Unix()}, nil
}

// ChangePassword 登录态改密（新 token 保当前会话）。
func (s *StoreUserService) ChangePassword(ctx context.Context, req *storefrontv1.ChangePasswordRequest) (*storefrontv1.ChangePasswordReply, error) {
	claims := ClaimsFromContext(ctx)
	if claims == nil {
		return nil, stdErrors.New("identity.UNAUTHORIZED")
	}
	u, err := s.pwd.ChangePassword(ctx, claims.Subject, req.GetOldPassword(), req.GetNewPassword())
	if err != nil {
		return nil, mapStoreAuthErr(err)
	}
	token, exp, err := s.signer.Issue(authn.RealmUser, u.ID, u.Username, 0)
	if err != nil {
		return nil, err
	}
	return &storefrontv1.ChangePasswordReply{Token: token, ExpiresAt: exp.Unix()}, nil
}

// UpdateProfile 改邮箱（Me 语义响应）。
func (s *StoreUserService) UpdateProfile(ctx context.Context, req *storefrontv1.UpdateProfileRequest) (*storefrontv1.MeReply, error) {
	claims := ClaimsFromContext(ctx)
	if claims == nil {
		return nil, stdErrors.New("identity.UNAUTHORIZED")
	}
	if err := s.pwd.UpdateProfile(ctx, claims.Subject, req.GetEmail()); err != nil {
		return nil, err
	}
	return s.Me(ctx, nil)
}
