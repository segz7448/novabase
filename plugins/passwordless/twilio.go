package passwordless

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

type Twilio struct {
	account, token, from, endpoint string
	client                         *http.Client
}

func (t *Twilio) Send(ctx context.Context, phone, code string) error {
	body := url.Values{"From": {t.from}, "To": {phone}, "Body": {"Your NOVABASE sign-in code is " + code + ". It expires in five minutes."}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.endpoint+"/2010-04-01/Accounts/"+t.account+"/Messages.json", strings.NewReader(body.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(t.account, t.token)
	res, err := t.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return errors.New("SMS provider did not accept the delivery")
	}
	return nil
}
