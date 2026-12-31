package cluster

import (
	"context"
	"sync"
	"time"

	"github.com/scalezilla/scalezilla/cri"
)

type containerList struct {
	namespace  string
	name       string
	replicaset string
	id         string
	cpu        uint64
	memory     uint64
	metadata   map[string]string
	node       string
	completed  bool
	err        error
}

// deploymentTracking holds requirements to track ongoing deployment
type deploymentTracking struct {
	name             string
	version          int64
	isCompleted      bool
	replicasDeployed uint64
	replicasTarget   uint64
	mustBeScheduled  bool
	ongoing          bool
	cspec            cri.CreateContainerSpec
	dspec            cri.DeploymentSpec
	state            deploymentState
	ctx              context.Context
	responseChan     chan<- error
}

// deployContainer holds requirements perform a container deployment
type deployContainer struct {
	ctx   context.Context
	name  string
	cspec cri.CreateContainerSpec
	dspec cri.DeploymentSpec
	state deploymentState
}

// deploymentList holds requirements to create new deployments by the scheduler
type deploymentList struct {
	ctx   context.Context
	name  string
	cspec cri.CreateContainerSpec
	dspec cri.DeploymentSpec
	state deploymentState
}

type binPackScheduler struct {
	// mu holds locking mecanism
	mu sync.RWMutex

	// list of planned containers by namespace, name and version
	planned map[string]map[int64][]containerList

	// list of containers deployed by namespace, name and version
	running map[string]map[int64][]containerList

	// list of deployment to track with their versions
	tracking map[string]map[int64]deploymentTracking

	// evaluationTimer is the frequency at which the node
	// will trigger evaluation placement
	evaluationTimer time.Duration

	// evaluationTrackingChan is used by an incoming deployment to trigger
	// an evaluation before the deployment itself
	evaluationTrackingChanReq chan deploymentTracking

	// deployContainerChanReq is used to deploy containers.
	// We use a chan in order to prevent data races.
	deployContainerChanReq chan deployContainer

	// evaluationTrackingChanResp chan deploymentTracking
}
