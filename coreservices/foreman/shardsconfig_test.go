package foreman

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/microbus-io/testarossa"

	"github.com/microbus-io/fabric/connector"
	"github.com/microbus-io/fabric/coreservices/configurator"
	"github.com/microbus-io/fabric/coreservices/foreman/foremanapi"
	"github.com/microbus-io/fabric/internal/utils"
)

// TestForeman_ShardsFromConfigFile starts the foreman with the Shards config as the documentation writes it.
func TestForeman_ShardsFromConfigFile(t *testing.T) {
	// No parallel - Changing the working directory
	ctx := t.Context()
	assert := testarossa.For(t)

	dir := t.TempDir()
	t.Chdir(dir)
	content := fmt.Sprintf(`
foreman.core:
  Shards: '[{"index":1,"dsn":"file:%s","maxConnections":4,"weight":2},{"index":2,"dsn":"file:%s","cordoned":true}]'
`, filepath.Join(dir, "1.sqlite"), filepath.Join(dir, "2.sqlite"))
	err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(content), 0o600)
	if !assert.NoError(err) {
		return
	}

	plane := utils.RandomIdentifier(12)
	configSvc := configurator.NewService()
	configSvc.SetDeployment(connector.LAB)
	configSvc.SetPlane(plane)
	err = configSvc.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer configSvc.Shutdown(ctx)

	svc := NewService()
	svc.SetDeployment(connector.LAB)
	svc.SetPlane(plane)
	err = svc.Startup(ctx)
	if !assert.NoError(err) {
		return
	}
	defer svc.Shutdown(ctx)

	specs := svc.Shards()
	if assert.Len(specs, 2) {
		assert.Equal(4, specs[0].MaxConnections)
		assert.Equal(2.0, specs[0].Weight)
		assert.True(specs[1].Cordoned)
	}
	shards, err := foremanapi.NewClient(svc).ShardInfo(ctx)
	if assert.NoError(err) && assert.Len(shards, 2) {
		assert.Expect(
			shards[0].Index, 1,
			shards[0].Error, "",
			shards[1].Index, 2,
			shards[1].Error, "",
		)
	}
}
