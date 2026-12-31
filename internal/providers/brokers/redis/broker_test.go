package redis

import (
	"context"
	"strings"
	"testing"
)

func TestOperatorWithAMalformedRedisURLSeesServeRefuseWithoutThePassword(t *testing.T) {
	_, err := Dial(context.Background(), "redis://:s3cret@redis:notaport/0", "messages")

	if err == nil || !strings.Contains(err.Error(), "REDIS_URL") || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("got %v, want an error naming REDIS_URL without the password", err)
	}
}
