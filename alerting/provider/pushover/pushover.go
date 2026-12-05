package pushover

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"

	"github.com/TwiN/gatus/v5/alerting/alert"
	"github.com/TwiN/gatus/v5/client"
	"github.com/TwiN/gatus/v5/config/endpoint"
	"github.com/TwiN/logr"
	"gopkg.in/yaml.v3"
)

const (
	ApiURL          = "https://api.pushover.net/1/messages.json"
	defaultPriority = 0

	// emergencyPriority is the Pushover priority that repeats until acknowledged and returns a receipt
	emergencyPriority = 2
)

var (
	// CancelReceiptURL is the endpoint to cancel the retries of a single emergency-priority message.
	// See https://pushover.net/api/receipts#cancel
	CancelReceiptURL = "https://api.pushover.net/1/receipts/%s/cancel.json"
	// CancelByTagURL is the endpoint to cancel the retries of all emergency-priority messages with a tag.
	// See https://pushover.net/api/receipts#cancel_by_tag
	CancelByTagURL = "https://api.pushover.net/1/receipts/cancel_by_tag/%s.json"
)

var (
	ErrInvalidApplicationToken = errors.New("application-token must be 30 characters long")
	ErrInvalidUserKey          = errors.New("user-key must be 30 characters long")
	ErrInvalidPriority         = errors.New("priority and resolved-priority must be between -2 and 2")
	ErrInvalidDevice           = errors.New("device name must have 25 characters or less")
)

type Config struct {
	// Key used to authenticate the application sending
	// See "Your Applications" on the dashboard, or add a new one: https://pushover.net/apps/build
	ApplicationToken string `yaml:"application-token"`

	// Key of the user or group the messages should be sent to
	UserKey string `yaml:"user-key"`

	// The title of your message
	// default: "Gatus: <endpoint>""
	Title string `yaml:"title,omitempty"`

	// Priority of all messages, ranging from -2 (very low) to 2 (Emergency)
	// default: 0
	Priority int `yaml:"priority,omitempty"`

	// Priority of resolved messages, ranging from -2 (very low) to 2 (Emergency)
	// default: 0
	ResolvedPriority int `yaml:"resolved-priority,omitempty"`

	// Sound of the messages (see: https://pushover.net/api#sounds)
	// default: "" (pushover)
	Sound string `yaml:"sound,omitempty"`

	// TTL of your message (https://pushover.net/api#ttl)
	// If priority is 2 then this parameter is ignored
	// default: 0
	TTL int `yaml:"ttl,omitempty"`

	// Device to send the message to (see: https://pushover.net/api#devices)
	// default: "" (all devices)
	Device string `yaml:"device,omitempty"`

	// Retry parameter specifies how often (in seconds) the Pushover servers will retry the notification to the user
	// Required when Priority is 2, otherwise ignored
	// Minimum value is 30 seconds
	// default: 60
	Retry int `yaml:"retry,omitempty"`

	// Expire parameter specifies how long (in seconds) the notification will continue to be retried
	// Required when Priority is 2, otherwise ignored
	// Maximum value is 10800 seconds (3 hours)
	// default: 3600
	Expire int `yaml:"expire,omitempty"`

	// CancelOnResolved cancels the retries of emergency-priority (priority 2) notifications through the
	// receipts API when the alert is resolved, and before a reminder is sent. Requires send-on-resolved.
	// See https://pushover.net/api/receipts
	// default: true
	CancelOnResolved *bool `yaml:"cancel-on-resolved,omitempty"`

	// TagPrefix is prepended to the tag attached to emergency-priority notifications ("gatus-<prefix>-<endpoint key>").
	// Set it when several Gatus instances share one application token, so that one instance's resolved alert
	// doesn't cancel another instance's notification for an endpoint with the same key.
	// default: ""
	TagPrefix string `yaml:"tag-prefix,omitempty"`
}

// isCancelOnResolved returns whether emergency-priority notifications should be cancelled on resolve
func (cfg *Config) isCancelOnResolved() bool {
	return cfg.CancelOnResolved == nil || *cfg.CancelOnResolved
}

func (cfg *Config) Validate() error {
	if cfg.Priority == 0 {
		cfg.Priority = defaultPriority
	}
	if cfg.ResolvedPriority == 0 {
		cfg.ResolvedPriority = defaultPriority
	}
	if len(cfg.ApplicationToken) != 30 {
		return ErrInvalidApplicationToken
	}
	if len(cfg.UserKey) != 30 {
		return ErrInvalidUserKey
	}
	if cfg.Priority < -2 || cfg.Priority > 2 || cfg.ResolvedPriority < -2 || cfg.ResolvedPriority > 2 {
		return ErrInvalidPriority
	}
	if len(cfg.Device) > 25 {
		return ErrInvalidDevice
	}
	// Set default values for retry and expire when priority is 2
	if cfg.Priority == 2 {
		if cfg.Retry == 0 {
			cfg.Retry = 60 // default: 60 seconds
		}
		if cfg.Expire == 0 {
			cfg.Expire = 3600 // default: 3600 seconds (1 hour)
		}
		// Validate retry and expire values
		if cfg.Retry < 30 {
			return errors.New("retry must be at least 30 seconds when priority is 2")
		}
		if cfg.Expire > 10800 {
			return errors.New("expire must not exceed 10800 seconds (3 hours) when priority is 2")
		}
	}
	if cfg.ResolvedPriority == 2 {
		if cfg.Retry == 0 {
			cfg.Retry = 60 // default: 60 seconds
		}
		if cfg.Expire == 0 {
			cfg.Expire = 3600 // default: 3600 seconds (1 hour)
		}
		// Validate retry and expire values
		if cfg.Retry < 30 {
			return errors.New("retry must be at least 30 seconds when resolved-priority is 2")
		}
		if cfg.Expire > 10800 {
			return errors.New("expire must not exceed 10800 seconds (3 hours) when resolved-priority is 2")
		}
	}
	return nil
}

func (cfg *Config) Merge(override *Config) {
	if len(override.ApplicationToken) > 0 {
		cfg.ApplicationToken = override.ApplicationToken
	}
	if len(override.UserKey) > 0 {
		cfg.UserKey = override.UserKey
	}
	if len(override.Title) > 0 {
		cfg.Title = override.Title
	}
	if override.Priority != 0 {
		cfg.Priority = override.Priority
	}
	if override.ResolvedPriority != 0 {
		cfg.ResolvedPriority = override.ResolvedPriority
	}
	if len(override.Sound) > 0 {
		cfg.Sound = override.Sound
	}
	if override.TTL > 0 {
		cfg.TTL = override.TTL
	}
	if len(override.Device) > 0 {
		cfg.Device = override.Device
	}
	if override.Retry > 0 {
		cfg.Retry = override.Retry
	}
	if override.Expire > 0 {
		cfg.Expire = override.Expire
	}
	if override.CancelOnResolved != nil {
		cfg.CancelOnResolved = override.CancelOnResolved
	}
	if len(override.TagPrefix) > 0 {
		cfg.TagPrefix = override.TagPrefix
	}
}

// AlertProvider is the configuration necessary for sending an alert using Pushover
type AlertProvider struct {
	DefaultConfig Config `yaml:",inline"`

	// DefaultAlert is the default alert configuration to use for endpoints with an alert of the appropriate type
	DefaultAlert *alert.Alert `yaml:"default-alert,omitempty"`
}

// Validate the provider's configuration
func (provider *AlertProvider) Validate() error {
	return provider.DefaultConfig.Validate()
}

// Send an alert using the provider
// Reference doc for pushover: https://pushover.net/api
func (provider *AlertProvider) Send(ep *endpoint.Endpoint, alert *alert.Alert, result *endpoint.Result, resolved bool) error {
	cfg, err := provider.GetConfig(ep.Group, alert)
	if err != nil {
		return err
	}
	// Emergency-priority notifications repeat until acknowledged or expired. Cancel the previous one when the
	// alert is resolved, and before a reminder replaces it, so that the retries stop.
	cancelling := cfg.Priority == emergencyPriority && cfg.isCancelOnResolved() && alert.IsSendingOnResolved()
	if cancelling && (resolved || len(alert.ResolveKey) > 0) {
		if err := provider.cancelEmergency(cfg, ep, alert); err != nil {
			// Don't let a failed cancel stop the notification itself
			logr.Errorf("[pushover.Send] Failed to cancel emergency-priority notification for endpoint with key=%s: %s", ep.Key(), err.Error())
		}
		alert.ResolveKey = ""
	}
	buffer := bytes.NewBuffer(provider.buildRequestBody(cfg, ep, alert, result, resolved))
	request, err := http.NewRequest(http.MethodPost, ApiURL, buffer)
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.GetHTTPClient(nil).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode > 399 {
		body, _ := io.ReadAll(response.Body)
		return fmt.Errorf("call to provider alert returned status code %d: %s", response.StatusCode, string(body))
	}
	if cancelling && !resolved {
		// Keep the receipt, so the notification can be cancelled once the alert is resolved
		var payload responsePayload
		if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
			// The tag still allows cancelling the notification, so don't fail the alert
			logr.Errorf("[pushover.Send] Ran into error decoding pushover response: %s", err.Error())
		} else {
			alert.ResolveKey = payload.Receipt
		}
	}
	return nil
}

type responsePayload struct {
	Status  int    `json:"status"`
	Receipt string `json:"receipt"`
}

// cancelEmergency cancels the retries of the endpoint's emergency-priority notification: by receipt if one was
// stored, otherwise by tag (for instance after a restart with in-memory storage).
func (provider *AlertProvider) cancelEmergency(cfg *Config, ep *endpoint.Endpoint, alert *alert.Alert) error {
	var cancelURL string
	if len(alert.ResolveKey) > 0 {
		cancelURL = fmt.Sprintf(CancelReceiptURL, url.PathEscape(alert.ResolveKey))
	} else {
		cancelURL = fmt.Sprintf(CancelByTagURL, url.PathEscape(emergencyTag(cfg, ep)))
	}
	body, _ := json.Marshal(map[string]string{"token": cfg.ApplicationToken})
	request, err := http.NewRequest(http.MethodPost, cancelURL, bytes.NewBuffer(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := client.GetHTTPClient(nil).Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode > 399 {
		responseBody, _ := io.ReadAll(response.Body)
		return fmt.Errorf("call to cancel returned status code %d: %s", response.StatusCode, string(responseBody))
	}
	return nil
}

// emergencyTag returns the tag attached to the endpoint's emergency-priority notifications
func emergencyTag(cfg *Config, ep *endpoint.Endpoint) string {
	if len(cfg.TagPrefix) > 0 {
		return "gatus-" + cfg.TagPrefix + "-" + ep.Key()
	}
	return "gatus-" + ep.Key()
}

type Body struct {
	Token    string `json:"token"`
	User     string `json:"user"`
	Title    string `json:"title,omitempty"`
	Message  string `json:"message"`
	Priority int    `json:"priority"`
	Html     int    `json:"html"`
	Sound    string `json:"sound,omitempty"`
	TTL      int    `json:"ttl,omitempty"`
	Device   string `json:"device,omitempty"`
	Retry    int    `json:"retry,omitempty"`
	Expire   int    `json:"expire,omitempty"`
	Tags     string `json:"tags,omitempty"`
}

// buildRequestBody builds the request body for the provider
func (provider *AlertProvider) buildRequestBody(cfg *Config, ep *endpoint.Endpoint, alert *alert.Alert, result *endpoint.Result, resolved bool) []byte {
	var message, formattedConditionResults string
	priority := cfg.Priority
	if resolved {
		priority = cfg.ResolvedPriority
		message = fmt.Sprintf("An alert for <b>%s</b> has been resolved after passing successfully %d time(s) in a row", ep.DisplayName(), alert.SuccessThreshold)
	} else {
		message = fmt.Sprintf("An alert for <b>%s</b> has been triggered due to having failed %d time(s) in a row", ep.DisplayName(), alert.FailureThreshold)
	}
	for _, conditionResult := range result.ConditionResults {
		var prefix string
		if conditionResult.Success {
			prefix = "✅"
		} else {
			prefix = "❌"
		}
		formattedConditionResults += fmt.Sprintf("\n%s - %s", prefix, conditionResult.Condition)
	}
	if len(alert.GetDescription()) > 0 {
		message += " with the following description: " + alert.GetDescription()
	}
	message += formattedConditionResults
	title := "Gatus: " + ep.DisplayName()
	if cfg.Title != "" {
		title = cfg.Title
	}
	bodyStruct := Body{
		Token:    cfg.ApplicationToken,
		User:     cfg.UserKey,
		Title:    title,
		Message:  message,
		Priority: priority,
		Html:     1,
		Sound:    cfg.Sound,
		TTL:      cfg.TTL,
		Device:   cfg.Device,
	}
	// Include retry and expire when priority is 2 (Emergency)
	if priority == emergencyPriority {
		bodyStruct.Retry = cfg.Retry
		bodyStruct.Expire = cfg.Expire
		// Tag triggered notifications, so they can be cancelled by tag if the receipt is lost
		if !resolved && cfg.isCancelOnResolved() {
			bodyStruct.Tags = emergencyTag(cfg, ep)
		}
	}
	body, _ := json.Marshal(bodyStruct)
	return body
}

// GetDefaultAlert returns the provider's default alert configuration
func (provider *AlertProvider) GetDefaultAlert() *alert.Alert {
	return provider.DefaultAlert
}

// GetConfig returns the configuration for the provider with the overrides applied
func (provider *AlertProvider) GetConfig(group string, alert *alert.Alert) (*Config, error) {
	cfg := provider.DefaultConfig
	// Handle alert overrides
	if len(alert.ProviderOverride) != 0 {
		overrideConfig := Config{}
		if err := yaml.Unmarshal(alert.ProviderOverrideAsBytes(), &overrideConfig); err != nil {
			return nil, err
		}
		cfg.Merge(&overrideConfig)
	}
	// Validate the configuration
	err := cfg.Validate()
	return &cfg, err
}

// ValidateOverrides validates the alert's provider override and, if present, the group override
func (provider *AlertProvider) ValidateOverrides(group string, alert *alert.Alert) error {
	_, err := provider.GetConfig(group, alert)
	return err
}
