package cluster

import (
	"crypto/rand"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/scalezilla/scalezilla/cri"
)

// newScheduler returns the initialized config to manage the bin pack scheduler
func newScheduler() *binPackScheduler {
	return &binPackScheduler{
		planned:                   make(map[string]map[int64][]containerList),
		running:                   make(map[string]map[int64][]containerList),
		tracking:                  make(map[string]map[int64]deploymentTracking),
		evaluationTimer:           time.Second,
		evaluationTrackingChanReq: make(chan deploymentTracking),
		deployContainerChanReq:    make(chan deployContainer),
	}
}

// evaluatePlacement evalutes on which node replicas can be deployed.
// It checks if enough resources are avalaible in order to perform the deployment.
func (c *Cluster) evaluatePlacement(spec cri.DeploymentSpec, state deploymentState) error {
	// We only have a pod with 1 container for now but soon we'll change that.
	// A pod must able to be on deployed on a node so totalCPU, totalMemory is needed
	// to know the total resources needed for this scheduling

	/*
		node:
		- cpu size = 1024 000 Mhz
		- memory size = 32Gio

		pod:
		- cpu 512Mhz
		- memory 1Gio

		cpu occupation = (n * pod cpu / node cpu) * 100%
		memory occupation = (n * pod memory / node memory) * 100%

		example:
		cpu occupation = 1 * 512 / 1024 000 = 0.05%
		memory occupation = 1 * 1 / 32 * 100 = 3,125%

		associate a weight to cpu and memory.
		weight:
		cpu: 1 means 1% of utilization
		memory: 1 means 1% of utilization

		Weight for cpu/memory is NOT really necessary but it will be used from user inputs only.

		final equation:
		cpu occupation = (n * pod cpu + n * pod cpu used/ node cpu) * 100%
		memory occupation = (n * pod memory + n * pod memory used / node memory) * 100%

		In the end only the percentage matters to know where to place pods.
		We also need to make sure to use minimum resources requested or the maximum one.
		Reserved cpu/memory will be taken in consideration later to prevent node saturation.
	*/

	var (
		replicasWithNewVersion uint64
		replicasPlanned        uint64
	)

	type resources struct {
		// total cpu and memory used by all deployments
		cpu, memory uint64

		// total node cpu and memory used by running deployments
		ncpu, nmemory uint64
	}

	nodes := make(map[string]resources)
	deploymentName := fmt.Sprintf("%s-%s", state.Namespace, state.Name)

	c.scheduler.mu.RLock()
	if dn, ok := c.scheduler.running[deploymentName]; ok {
		if run, ok := dn[state.NewRollingVersion]; ok {
			replicasWithNewVersion = uint64(len(run))
		}

		for _, dnVersion := range dn {
			for _, ctrl := range dnVersion {
				if node, ok := nodes[ctrl.node]; ok {
					node.cpu += ctrl.cpu
					node.memory += ctrl.memory
				} else {
					nodes[ctrl.node] = resources{cpu: ctrl.cpu, memory: ctrl.memory}
				}
			}
		}
	}

	for _, dn := range c.scheduler.running {
		for _, containers := range dn {
			for _, container := range containers {
				if node, ok := nodes[container.node]; ok {
					node.ncpu += container.cpu
					node.nmemory += container.memory
				} else {
					nodes[container.node] = resources{ncpu: container.cpu, nmemory: container.memory}
				}
			}
		}
	}

	if dn, ok := c.scheduler.planned[deploymentName]; ok {
		if run, ok := dn[state.NewRollingVersion]; ok {
			replicasPlanned = uint64(len(run))
		}
	}
	c.scheduler.mu.RUnlock()

	replicas := scaleUp(float64(replicasWithNewVersion), float64(spec.Deployment.Replicas), float64(spec.Deployment.MaxSurge))

	if c.dev {
		if spec.Deployment.Replicas == replicasPlanned {
			return nil
		}

		var totalMemory, totalCPU uint64
		if len(nodes) > 0 {
			totalMemory = uint64(c.systemInfo.Memory.Total)
			totalCPU = uint64(c.systemInfo.CPU.CPU) * uint64(c.systemInfo.CPU.Frequency)
		}

		if compact(float64(spec.Deployment.Pod.Container.Resources.CPU), float64(totalCPU), c.systemInfo.CPU.CumulativeFrequency) >= 100 {
			return fmt.Errorf("CPU resources exhausted on %s", c.config.Hostname)
		}

		if compact(float64(spec.Deployment.Pod.Container.Resources.Memory), float64(totalMemory), float64(c.systemInfo.Memory.Total)) >= 100 {
			return fmt.Errorf("Memory resources exhausted on %s", c.config.Hostname)
		}

		c.scheduler.mu.Lock()
		if _, ok := c.scheduler.planned[deploymentName][state.NewRollingVersion]; ok {
			for range replicas {
				c.scheduler.planned[deploymentName][state.NewRollingVersion] = append(c.scheduler.planned[deploymentName][state.NewRollingVersion], containerList{
					namespace:  state.Namespace,
					name:       state.Name,
					replicaset: state.Content[uint64(state.NewRollingVersion)].ReplicaSetID,
					id:         string(strings.ToLower(rand.Text())[:10]),
					cpu:        spec.Deployment.Pod.Container.Resources.CPU,
					memory:     spec.Deployment.Pod.Container.Resources.Memory,
					metadata:   spec.Deployment.Metadata,
					node:       c.config.Hostname,
				})
			}
		} else {
			planList := make(map[int64][]containerList, spec.Deployment.Replicas)
			for range replicas {
				planList[state.NewRollingVersion] = append(planList[state.NewRollingVersion], containerList{
					namespace:  state.Namespace,
					name:       state.Name,
					replicaset: state.Content[uint64(state.NewRollingVersion)].ReplicaSetID,
					id:         string(strings.ToLower(rand.Text())[:10]),
					cpu:        spec.Deployment.Pod.Container.Resources.CPU,
					memory:     spec.Deployment.Pod.Container.Resources.Memory,
					metadata:   spec.Deployment.Metadata,
					node:       c.config.Hostname,
				})
				c.scheduler.planned[deploymentName] = planList
			}
		}
		c.scheduler.mu.Unlock()
	}

	return nil
}

// compact calculates the percentage of resources that will be used
// to schedule a pod on a node. The scale down is not taken in consideration.
// This binpacking mode allows us to fit as much pods as possible on a node
// to potentially reduce the amount of nodes in the clusters
func compact(requested, used, total float64) uint64 {
	return uint64(math.Ceil(((requested + used) / total) * 100))
}

// scaleUp calculate the amount of replicas to be deployed at once
func scaleUp(current, replicas, maxSurge float64) uint64 {
	return uint64(math.Ceil((replicas - current) * (maxSurge / 100)))
}

// // deployContainer deploys the provided container spec
// func (c *Cluster) deployContainer(ctx context.Context, name string, cspec cri.CreateContainerSpec, dspec cri.DeploymentSpec, state deploymentState) {
// 	if c.dev {
// 		var (
// 			wg            sync.WaitGroup
// 			containerList []containerList
// 			err           error
// 			responseChan  chan<- error
// 			isCompleted   bool
// 		)

// 		c.scheduler.mu.RLock()
// 		if m, ok := c.scheduler.planned[name]; ok {
// 			if cList, ok := m[state.NewRollingVersion]; ok {
// 				containerList = slices.Clone(cList)
// 			}
// 		}
// 		c.scheduler.mu.RUnlock()

// 		for i, container := range containerList {
// 			newSpec := cspec
// 			newSpec.ContainerID = newSpec.ContainerID + "-" + container.id
// 			newSpec.ContainerName = newSpec.ContainerID
// 			newSpec.Replicaset = container.replicaset
// 			newSpec.PodID = container.id
// 			if !container.completed {
// 				wg.Go(func() {
// 					c.logger.Info().
// 						Str("component", "deployment").
// 						Str("namespace", dspec.Deployment.Namespace).
// 						Str("deploymentName", dspec.Deployment.Name).
// 						Str("pod", dspec.Deployment.Pod.Name).
// 						Str("container", newSpec.ContainerID).
// 						Str("version", fmt.Sprintf("%d", state.NewRollingVersion)).
// 						Msgf("start deploying container")

// 					c.scheduler.mu.Lock()
// 					containerList[i].err = c.di.createContainerFunc(ctx, newSpec)
// 					if containerList[i].err != nil {
// 						err = containerList[i].err
// 					}
// 					containerList[i].completed = true
// 					c.scheduler.mu.Unlock()
// 				})
// 			}
// 		}
// 		wg.Wait()

// 		c.scheduler.mu.Lock()
// 		if m, ok := c.scheduler.planned[name]; ok {
// 			if _, ok := m[state.NewRollingVersion]; ok {
// 				for k, v := range containerList {
// 					if m[state.NewRollingVersion][k].id == v.id {
// 						m[state.NewRollingVersion][k] = v
// 					}
// 				}
// 			}
// 		}

// 		if tracking, ok := c.scheduler.tracking[name]; ok {
// 			if newRollingVersion, ok := tracking[state.NewRollingVersion]; ok {
// 				newRollingVersion.replicasDeployed = uint64(len(containerList))
// 				newRollingVersion.isCompleted = newRollingVersion.replicasDeployed == newRollingVersion.replicasTarget
// 				isCompleted = newRollingVersion.isCompleted
// 				newRollingVersion.ongoing = false
// 				responseChan = newRollingVersion.responseChan
// 				if err != nil {
// 					newRollingVersion.mustBeScheduled = false
// 				}
// 				c.scheduler.tracking[name][state.NewRollingVersion] = newRollingVersion
// 			}
// 		}
// 		c.scheduler.mu.Unlock()

// 		if err != nil {
// 			select {
// 			case <-ctx.Done():
// 			case responseChan <- err:
// 			case <-time.After(100 * time.Millisecond):
// 			}
// 		}

// 		if isCompleted {
// 			select {
// 			case <-ctx.Done():
// 			case responseChan <- nil:
// 			case <-time.After(100 * time.Millisecond):
// 			}
// 		}
// 	}
// }
