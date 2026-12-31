package cluster

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"
)

// schedulerLoop treats all requests regarding containers scheduling
func (c *Cluster) schedulerLoop() {
	evaluationTimer := time.NewTicker(c.scheduler.evaluationTimer)
	defer evaluationTimer.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return

		case <-evaluationTimer.C:
			var dlist []deploymentList
			c.scheduler.mu.RLock()
			tracking := maps.Clone(c.scheduler.tracking)
			c.scheduler.mu.RUnlock()
			for _, track := range tracking {
				for _, deployment := range track {
					if !deployment.isCompleted && deployment.mustBeScheduled && !deployment.ongoing {
						deploymentName := fmt.Sprintf("%s-%s", deployment.state.Namespace, deployment.state.Name)
						deployment.ongoing = true
						if dn, ok := c.scheduler.tracking[deploymentName]; ok {
							if _, ok := dn[deployment.version]; ok {
								c.scheduler.tracking[deploymentName][deployment.version] = deployment
								if err := c.evaluatePlacement(deployment.dspec, deployment.state); err != nil {
									deployment.responseChan <- err
									deployment.mustBeScheduled = false
									deployment.ongoing = false
									c.scheduler.tracking[deploymentName][deployment.version] = deployment
								} else {
									dlist = append(dlist, deploymentList{
										ctx:   deployment.ctx,
										name:  deploymentName,
										cspec: deployment.cspec,
										dspec: deployment.dspec,
										state: deployment.state,
									})
								}
							}
						}
					}
				}
			}

			for _, v := range dlist {
				// go c.deployContainer(v.ctx, v.name, v.cspec, v.dspec, v.state)
				//nolint staticcheck
				c.scheduler.deployContainerChanReq <- deployContainer{
					ctx:   v.ctx,
					name:  v.name,
					cspec: v.cspec,
					dspec: v.dspec,
					state: v.state,
				}
			}

		case data, ok := <-c.scheduler.evaluationTrackingChanReq:
			if ok {
				deploymentName := fmt.Sprintf("%s-%s", data.state.Namespace, data.state.Name)
				track := make(map[int64]deploymentTracking)
				track[data.version] = data
				c.scheduler.tracking[deploymentName] = track
			}
		}
	}
}

// schedulerDeploymentLoop treats all requests regarding containers deployments
func (c *Cluster) schedulerDeploymentLoop() {
	evaluationTimer := time.NewTicker(c.scheduler.evaluationTimer)
	defer evaluationTimer.Stop()

	for {
		select {
		case <-c.ctx.Done():
			return

		case data, ok := <-c.scheduler.deployContainerChanReq:
			if ok {
				if c.dev {
					var (
						wg            sync.WaitGroup
						containerList []containerList
						err           error
						responseChan  chan<- error
						isCompleted   bool
					)
					if m, ok := c.scheduler.planned[data.name]; ok {
						if cList, ok := m[data.state.NewRollingVersion]; ok {
							containerList = slices.Clone(cList)
						}
					}

					for i, container := range containerList {
						newSpec := data.cspec
						newSpec.ContainerID = newSpec.ContainerID + "-" + container.id
						newSpec.ContainerName = newSpec.ContainerID
						newSpec.Replicaset = container.replicaset
						newSpec.PodID = container.id
						if !container.completed {
							wg.Go(func() {
								c.logger.Info().
									Str("component", "deployment").
									Str("namespace", data.dspec.Deployment.Namespace).
									Str("deploymentName", data.dspec.Deployment.Name).
									Str("pod", data.dspec.Deployment.Pod.Name).
									Str("container", newSpec.ContainerID).
									Str("version", fmt.Sprintf("%d", data.state.NewRollingVersion)).
									Msgf("start deploying container")

								c.scheduler.mu.Lock()
								containerList[i].err = c.di.createContainerFunc(data.ctx, newSpec)
								if containerList[i].err != nil {
									err = containerList[i].err
									c.logger.Error().Err(err).
										Str("component", "deployment").
										Str("namespace", data.dspec.Deployment.Namespace).
										Str("deploymentName", data.dspec.Deployment.Name).
										Str("pod", data.dspec.Deployment.Pod.Name).
										Str("container", newSpec.ContainerID).
										Str("version", fmt.Sprintf("%d", data.state.NewRollingVersion)).
										Msgf("deploying container failed")
								} else {
									c.logger.Info().
										Str("component", "deployment").
										Str("namespace", data.dspec.Deployment.Namespace).
										Str("deploymentName", data.dspec.Deployment.Name).
										Str("pod", data.dspec.Deployment.Pod.Name).
										Str("container", newSpec.ContainerID).
										Str("version", fmt.Sprintf("%d", data.state.NewRollingVersion)).
										Msgf("deploying container completed")
								}
								containerList[i].completed = true
								c.scheduler.mu.Unlock()
							})
						}
					}
					wg.Wait()

					if m, ok := c.scheduler.planned[data.name]; ok {
						if _, ok := m[data.state.NewRollingVersion]; ok {
							for k, v := range containerList {
								if m[data.state.NewRollingVersion][k].id == v.id {
									m[data.state.NewRollingVersion][k] = v
								}
							}
						}
					}

					if tracking, ok := c.scheduler.tracking[data.name]; ok {
						if newRollingVersion, ok := tracking[data.state.NewRollingVersion]; ok {
							newRollingVersion.replicasDeployed = uint64(len(containerList))
							newRollingVersion.isCompleted = newRollingVersion.replicasDeployed == newRollingVersion.replicasTarget
							isCompleted = newRollingVersion.isCompleted
							newRollingVersion.ongoing = false
							responseChan = newRollingVersion.responseChan
							if err != nil {
								newRollingVersion.mustBeScheduled = false
							}
							c.scheduler.mu.Lock()
							c.scheduler.tracking[data.name][data.state.NewRollingVersion] = newRollingVersion
							c.scheduler.mu.Unlock()
						}
					}

					if err != nil {
						select {
						case <-data.ctx.Done():
						case responseChan <- err:
						case <-time.After(100 * time.Millisecond):
						}
					}

					if isCompleted {
						select {
						case <-data.ctx.Done():
						case responseChan <- nil:
						case <-time.After(100 * time.Millisecond):
						}
					}
				}
			}
		}
	}
}
