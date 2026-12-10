package auth

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"

	"github.com/golang-jwt/jwt/v5"
	"github.com/segz7448/novabase/tools/auth/internal/jwk"
	"github.com/segz7448/novabase/tools/types"
	"github.com/spf13/cast"
	"golang.org/x/oauth2"
)

const NameSlack = "slack"

func init() { Providers[NameSlack] = wrapFactory(NewSlackProvider) }

// Slack implements Sign in with Slack (OpenID Connect authorization-code flow).
type Slack struct {
	BaseProvider
	nonce   string
	jwksURL string
}

func NewSlackProvider() *Slack {
	return &Slack{BaseProvider: BaseProvider{ctx: context.Background(), displayName: "Slack", order: 25, pkce: true,
		scopes: []string{"openid", "profile", "email"}, authURL: "https://slack.com/openid/connect/authorize",
		tokenURL: "https://slack.com/api/openid.connect.token", userInfoURL: "https://slack.com/api/openid.connect.userInfo",
	}, jwksURL: "https://slack.com/openid/connect/keys"}
}

func (p *Slack) SetNonce(nonce string) { p.nonce = nonce }

func (p *Slack) BuildAuthURL(state string, opts ...oauth2.AuthCodeOption) string {
	return p.BaseProvider.BuildAuthURL(state, append(opts, oauth2.SetAuthURLParam("nonce", state))...)
}

func (p *Slack) FetchRawUserInfo(token *oauth2.Token) ([]byte, error) {
	req, err := http.NewRequestWithContext(p.ctx, "POST", p.userInfoURL, nil)
	if err != nil {
		return nil, err
	}
	return p.sendRawUserInfoRequest(req, token)
}

func (p *Slack) FetchAuthUser(token *oauth2.Token) (*AuthUser, error) {
	raw, _ := token.Extra("id_token").(string)
	if raw == "" || p.nonce == "" {
		return nil, errors.New("Slack did not return a usable identity token")
	}
	var claims jwt.MapClaims
	parsed, _, err := jwt.NewParser(jwt.WithValidMethods([]string{"RS256"})).ParseUnverified(raw, &claims)
	if err != nil || parsed.Method.Alg() != "RS256" {
		return nil, errors.New("invalid Slack identity token")
	}
	keyURL := p.jwksURL
	if override := cast.ToString(p.Extra()["jwksURL"]); override != "" {
		keyURL = override
	}
	if err := jwk.ValidateTokenSignature(p.ctx, raw, keyURL); err != nil {
		return nil, errors.New("invalid Slack identity token signature")
	}
	validator := jwt.NewValidator(jwt.WithIssuer("https://slack.com"), jwt.WithAudience(p.ClientId()), jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithLeeway(idTokenLeeway))
	if err := validator.Validate(claims); err != nil {
		return nil, errors.New("invalid Slack identity claims")
	}
	subject, _ := claims.GetSubject()
	nonce, _ := claims["nonce"].(string)
	if subject == "" || nonce != p.nonce {
		return nil, errors.New("Slack identity did not match the login request")
	}
	data, err := p.FetchRawUserInfo(token)
	if err != nil {
		return nil, err
	}
	var rawInfo map[string]any
	if err := json.Unmarshal(data, &rawInfo); err != nil {
		return nil, err
	}
	var info struct {
		OK       bool   `json:"ok"`
		ID       string `json:"sub"`
		Name     string `json:"name"`
		Picture  string `json:"picture"`
		Email    string `json:"email"`
		Verified bool   `json:"email_verified"`
	}
	if err := json.Unmarshal(data, &info); err != nil || !info.OK || info.ID != subject {
		return nil, errors.New("invalid Slack user info")
	}
	user := &AuthUser{Id: info.ID, Name: info.Name, AvatarURL: info.Picture, RawUser: rawInfo, AccessToken: token.AccessToken, RefreshToken: token.RefreshToken}
	if info.Verified {
		user.Email = info.Email
	}
	user.Expiry, _ = types.ParseDateTime(token.Expiry)
	return user, nil
}
