package cluster

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scalezilla/scalezilla/cri"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCluster_scheduler(t *testing.T) {
	assert := assert.New(t)
	t.Run("evaluate_placement_and_deploy_dev_success", func(t *testing.T) {
		cfg := basicClusterConfig{randomPort: true, dev: true}
		cluster := makeBasicCluster(cfg)
		cluster.ctx = context.Background()
		defer func() {
			_ = os.RemoveAll(cluster.config.DataDir)
		}()

		workingDir, err := os.Getwd()
		assert.Nil(err)
		configDir := "testdata/deployments"
		configFile := filepath.Join(workingDir, configDir, "basic_success_replicas.hcl")
		data, err := os.ReadFile(configFile)
		assert.Nil(err)

		spec, err := cluster.parseDeployment(data)
		assert.Nil(err)

		cluster.di.createContainerFunc = func(ctx context.Context, spec cri.CreateContainerSpec) error {
			return nil
		}

		replicaSetID := string(strings.ToLower(rand.Text())[:10])
		version := uint64(1)
		dc := deploymentContent{
			RawContent:   string(data),
			Version:      version,
			CreatedAt:    time.Now(),
			ReplicaSetID: replicaSetID,
		}

		content := make(map[uint64]deploymentContent, 1)
		content[dc.Version] = dc
		state := deploymentState{
			Kind:               deploymentCommandSet,
			Name:               spec.Deployment.Name,
			NewRollingVersion:  int64(version),
			CurrentUsedVersion: version,
			Content:            content,
			MustBeStarted:      true,
		}

		assert.NoError(cluster.checkSystemInfo())

		cluster.scheduler.evaluationTimer = 500 * time.Millisecond
		cspec := cri.CreateContainerSpec{
			Namespace:   spec.Deployment.Namespace,
			ContainerID: fmt.Sprintf("%s-%s-%s", spec.Deployment.Name, replicaSetID, spec.Deployment.Pod.Container.Name),
			Image: cri.ImageSpec{
				Image: spec.Deployment.Pod.Container.Image,
			},
			DefaultLogPath: "/var/log/containerd",
			Labels:         spec.Deployment.Metadata,
		}

		responseChan := make(chan error, 2)
		tracking := deploymentTracking{
			name:            spec.Deployment.Name,
			version:         state.NewRollingVersion,
			replicasTarget:  spec.Deployment.Replicas,
			mustBeScheduled: true,
			cspec:           cspec,
			dspec:           spec,
			state:           state,
			ctx:             cluster.ctx,
			responseChan:    responseChan,
		}

		cluster.wg.Go(cluster.schedulerLoop)
		cluster.wg.Go(cluster.schedulerDeploymentLoop)
		assert.NoError(cluster.evaluatePlacement(spec, state))
		cluster.scheduler.evaluationTrackingChanReq <- tracking
		assert.NoError(cluster.evaluatePlacement(spec, state))

		errChan := <-responseChan
		assert.NoError(errChan)
	})

	t.Run("evaluate_placement_and_deploy_dev_cpu_exhausted", func(t *testing.T) {
		cfg := basicClusterConfig{randomPort: true, dev: true}
		cluster := makeBasicCluster(cfg)
		cluster.ctx = context.Background()
		defer func() {
			_ = os.RemoveAll(cluster.config.DataDir)
		}()

		workingDir, err := os.Getwd()
		assert.Nil(err)
		configDir := "testdata/deployments"
		configFile := filepath.Join(workingDir, configDir, "basic_success_replicas.hcl")
		data, err := os.ReadFile(configFile)
		assert.Nil(err)

		spec, err := cluster.parseDeployment(data)
		assert.Nil(err)
		spec.Deployment.Replicas = 10

		cluster.di.createContainerFunc = func(ctx context.Context, spec cri.CreateContainerSpec) error {
			return nil
		}

		replicaSetID := string(strings.ToLower(rand.Text())[:10])
		version := uint64(1)
		dc := deploymentContent{
			RawContent:   string(data),
			Version:      version,
			CreatedAt:    time.Now(),
			ReplicaSetID: replicaSetID,
		}

		content := make(map[uint64]deploymentContent, 1)
		content[dc.Version] = dc
		state := deploymentState{
			Kind:               deploymentCommandSet,
			Name:               spec.Deployment.Name,
			NewRollingVersion:  int64(version),
			CurrentUsedVersion: version,
			Content:            content,
			MustBeStarted:      true,
		}

		assert.NoError(cluster.checkSystemInfo())
		// the following is only a fix only for CI
		cluster.systemInfo.OS.Hostname = "dev"

		cluster.scheduler.evaluationTimer = 500 * time.Millisecond
		cspec := cri.CreateContainerSpec{
			Namespace:   spec.Deployment.Namespace,
			ContainerID: fmt.Sprintf("%s-%s-%s", spec.Deployment.Name, replicaSetID, spec.Deployment.Pod.Container.Name),
			Image: cri.ImageSpec{
				Image: spec.Deployment.Pod.Container.Image,
			},
			DefaultLogPath: "/var/log/containerd",
			Labels:         spec.Deployment.Metadata,
		}

		responseChan := make(chan error, 2)
		tracking := deploymentTracking{
			name:            spec.Deployment.Name,
			version:         state.NewRollingVersion,
			replicasTarget:  spec.Deployment.Replicas,
			mustBeScheduled: true,
			cspec:           cspec,
			dspec:           spec,
			state:           state,
			ctx:             cluster.ctx,
			responseChan:    responseChan,
		}

		cluster.wg.Go(cluster.schedulerLoop)
		cluster.wg.Go(cluster.schedulerDeploymentLoop)
		assert.NoError(cluster.evaluatePlacement(spec, state))
		cluster.scheduler.evaluationTrackingChanReq <- tracking

		deploymentName := fmt.Sprintf("%s-%s", state.Namespace, state.Name)
		require.NotNil(t, cluster.scheduler.planned[deploymentName])
		cluster.scheduler.mu.Lock()
		if p, ok := cluster.scheduler.planned[deploymentName]; ok {
			if d, ok := p[state.NewRollingVersion]; ok {
				require.Greater(t, len(d), 0)
				c := d[0]
				c.completed = true
				c.id = string(strings.ToLower(rand.Text())[:10])
				d = append(d, c)
				x := maps.Clone(p)
				x[state.NewRollingVersion] = d
				cluster.scheduler.running[deploymentName] = x
			}
		}
		cluster.scheduler.mu.Unlock()
		cluster.systemInfo.CPU.CumulativeFrequency = float64(cluster.systemInfo.CPU.CPU * uint32(cluster.systemInfo.CPU.Frequency))
		assert.Error(cluster.evaluatePlacement(spec, state))
	})

	t.Run("evaluate_placement_and_deploy_dev_memory_exhausted", func(t *testing.T) {
		cfg := basicClusterConfig{randomPort: true, dev: true}
		cluster := makeBasicCluster(cfg)
		cluster.ctx = context.Background()
		defer func() {
			_ = os.RemoveAll(cluster.config.DataDir)
		}()

		workingDir, err := os.Getwd()
		assert.Nil(err)
		configDir := "testdata/deployments"
		configFile := filepath.Join(workingDir, configDir, "basic_success_replicas.hcl")
		data, err := os.ReadFile(configFile)
		assert.Nil(err)

		spec, err := cluster.parseDeployment(data)
		assert.Nil(err)
		spec.Deployment.Replicas = 10

		cluster.di.createContainerFunc = func(ctx context.Context, spec cri.CreateContainerSpec) error {
			return nil
		}

		replicaSetID := string(strings.ToLower(rand.Text())[:10])
		version := uint64(1)
		dc := deploymentContent{
			RawContent:   string(data),
			Version:      version,
			CreatedAt:    time.Now(),
			ReplicaSetID: replicaSetID,
		}

		content := make(map[uint64]deploymentContent, 1)
		content[dc.Version] = dc
		state := deploymentState{
			Kind:               deploymentCommandSet,
			Name:               spec.Deployment.Name,
			NewRollingVersion:  int64(version),
			CurrentUsedVersion: version,
			Content:            content,
			MustBeStarted:      true,
		}

		assert.NoError(cluster.checkSystemInfo())
		// the following is only a fix only for CI
		cluster.systemInfo.OS.Hostname = "dev"

		cluster.scheduler.evaluationTimer = 500 * time.Millisecond
		cspec := cri.CreateContainerSpec{
			Namespace:   spec.Deployment.Namespace,
			ContainerID: fmt.Sprintf("%s-%s-%s", spec.Deployment.Name, replicaSetID, spec.Deployment.Pod.Container.Name),
			Image: cri.ImageSpec{
				Image: spec.Deployment.Pod.Container.Image,
			},
			DefaultLogPath: "/var/log/containerd",
			Labels:         spec.Deployment.Metadata,
		}

		responseChan := make(chan error, 2)
		tracking := deploymentTracking{
			name:            spec.Deployment.Name,
			version:         state.NewRollingVersion,
			replicasTarget:  spec.Deployment.Replicas,
			mustBeScheduled: true,
			cspec:           cspec,
			dspec:           spec,
			state:           state,
			ctx:             cluster.ctx,
			responseChan:    responseChan,
		}

		cluster.wg.Go(cluster.schedulerLoop)
		cluster.wg.Go(cluster.schedulerDeploymentLoop)
		assert.NoError(cluster.evaluatePlacement(spec, state))
		cluster.scheduler.evaluationTrackingChanReq <- tracking

		deploymentName := fmt.Sprintf("%s-%s", state.Namespace, state.Name)
		require.NotNil(t, cluster.scheduler.planned[deploymentName])
		cluster.scheduler.mu.Lock()
		if p, ok := cluster.scheduler.planned[deploymentName]; ok {
			if d, ok := p[state.NewRollingVersion]; ok {
				require.Greater(t, len(d), 0)
				c := d[0]
				c.completed = true
				c.id = string(strings.ToLower(rand.Text())[:10])
				d = append(d, c)
				x := maps.Clone(p)
				x[state.NewRollingVersion] = d
				cluster.scheduler.running[deploymentName] = x
			}
		}
		cluster.scheduler.mu.Unlock()
		cluster.systemInfo.CPU.CumulativeFrequency = float64(2 * uint32(cluster.systemInfo.CPU.Frequency))
		// cluster.systemInfo.Memory.Total = float64(2 * uint32(cluster.systemInfo.CPU.Frequency))
		assert.Error(cluster.evaluatePlacement(spec, state))
	})

	t.Run("evaluate_placement_and_deploy_dev_error", func(t *testing.T) {
		cfg := basicClusterConfig{randomPort: true, dev: true}
		cluster := makeBasicCluster(cfg)
		cluster.ctx = context.Background()
		defer func() {
			_ = os.RemoveAll(cluster.config.DataDir)
		}()

		workingDir, err := os.Getwd()
		assert.Nil(err)
		configDir := "testdata/deployments"
		configFile := filepath.Join(workingDir, configDir, "basic_success_replicas.hcl")
		data, err := os.ReadFile(configFile)
		assert.Nil(err)

		spec, err := cluster.parseDeployment(data)
		assert.Nil(err)

		cluster.di.createContainerFunc = func(ctx context.Context, spec cri.CreateContainerSpec) error {
			return fmt.Errorf("fail to create container")
		}

		replicaSetID := string(strings.ToLower(rand.Text())[:10])
		version := uint64(1)
		dc := deploymentContent{
			RawContent:   string(data),
			Version:      version,
			CreatedAt:    time.Now(),
			ReplicaSetID: replicaSetID,
		}

		content := make(map[uint64]deploymentContent, 1)
		content[dc.Version] = dc
		state := deploymentState{
			Kind:               deploymentCommandSet,
			Name:               spec.Deployment.Name,
			NewRollingVersion:  int64(version),
			CurrentUsedVersion: version,
			Content:            content,
			MustBeStarted:      true,
		}

		assert.NoError(cluster.checkSystemInfo())

		cluster.scheduler.evaluationTimer = 500 * time.Millisecond
		cspec := cri.CreateContainerSpec{
			Namespace:   spec.Deployment.Namespace,
			ContainerID: fmt.Sprintf("%s-%s-%s", spec.Deployment.Name, replicaSetID, spec.Deployment.Pod.Container.Name),
			Image: cri.ImageSpec{
				Image: spec.Deployment.Pod.Container.Image,
			},
			DefaultLogPath: "/var/log/containerd",
			Labels:         spec.Deployment.Metadata,
		}

		responseChan := make(chan error, 2)
		tracking := deploymentTracking{
			name:            spec.Deployment.Name,
			version:         state.NewRollingVersion,
			replicasTarget:  spec.Deployment.Replicas,
			mustBeScheduled: true,
			cspec:           cspec,
			dspec:           spec,
			state:           state,
			ctx:             cluster.ctx,
			responseChan:    responseChan,
		}

		cluster.wg.Go(cluster.schedulerLoop)
		cluster.wg.Go(cluster.schedulerDeploymentLoop)
		assert.NoError(cluster.evaluatePlacement(spec, state))
		cluster.scheduler.evaluationTrackingChanReq <- tracking
		assert.NoError(cluster.evaluatePlacement(spec, state))

		errChan := <-responseChan
		assert.Error(errChan)
	})

	t.Run("compact", func(t *testing.T) {
		assert.Equal(uint64(100), compact(100, 0, 100))
		assert.Equal(uint64(10), compact(10, 0, 100))
		assert.Equal(uint64(60), compact(10, 50, 100))
	})

	t.Run("scale_up", func(t *testing.T) {
		assert.Equal(uint64(1), scaleUp(0, 1, 25))
		assert.Equal(uint64(1), scaleUp(0, 2, 25))

		assert.Equal(uint64(5), scaleUp(0, 20, 25))
		assert.Equal(uint64(4), scaleUp(5, 20, 25))
		assert.Equal(uint64(3), scaleUp(9, 20, 25))
		assert.Equal(uint64(2), scaleUp(12, 20, 25))
		assert.Equal(uint64(2), scaleUp(15, 20, 25))
		assert.Equal(uint64(1), scaleUp(17, 20, 25))
		assert.Equal(uint64(1), scaleUp(18, 20, 25))
		assert.Equal(uint64(1), scaleUp(19, 20, 25))
		assert.Equal(uint64(1), scaleUp(19, 20, 25))
		assert.Equal(uint64(0), scaleUp(20, 20, 25))
	})
}
