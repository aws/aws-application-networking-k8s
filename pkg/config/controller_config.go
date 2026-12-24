package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"time"

	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/feature/ec2/imds"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	ec2types "github.com/aws/aws-sdk-go-v2/service/ec2/types"
)

const (
	LatticeGatewayControllerName = "application-networking.k8s.aws/gateway-api-controller"
	defaultLogLevel              = "Info"
)

const (
	REGION                           = "REGION"
	CLUSTER_VPC_ID                   = "CLUSTER_VPC_ID"
	CLUSTER_NAME                     = "CLUSTER_NAME"
	DEFAULT_SERVICE_NETWORK          = "DEFAULT_SERVICE_NETWORK"
	DISABLE_TAGGING_SERVICE_API      = "DISABLE_TAGGING_SERVICE_API"
	DISABLE_CONTROLLER_ID_USER_AGENT = "DISABLE_CONTROLLER_ID_USER_AGENT"
	ENABLE_SERVICE_NETWORK_OVERRIDE  = "ENABLE_SERVICE_NETWORK_OVERRIDE"
	AWS_ACCOUNT_ID                   = "AWS_ACCOUNT_ID"
	DEV_MODE                         = "DEV_MODE"
	WEBHOOK_ENABLED                  = "WEBHOOK_ENABLED"
	ROUTE_MAX_CONCURRENT_RECONCILES  = "ROUTE_MAX_CONCURRENT_RECONCILES"
	RECONCILE_DEFAULT_RESYNC_SECONDS = "RECONCILE_DEFAULT_RESYNC_SECONDS"
	// ENABLE_MAKE_BEFORE_BREAK_TARGETS keeps targets that left the model registered
	// until their replacements are healthy (or the timeout passes).
	ENABLE_MAKE_BEFORE_BREAK_TARGETS  = "ENABLE_MAKE_BEFORE_BREAK_TARGETS"
	MAKE_BEFORE_BREAK_TARGETS_TIMEOUT = "MAKE_BEFORE_BREAK_TARGETS_TIMEOUT"

	defaultMakeBeforeBreakTargetsTimeout = 5 * time.Minute
)

var VpcID = ""
var AccountID = ""
var Region = ""
var DefaultServiceNetwork = ""
var ClusterName = ""
var DevMode = ""
var WebhookEnabled = ""

var DisableTaggingServiceAPI = false
var DisableControllerIDUserAgent = false
var ServiceNetworkOverrideMode = false
var RouteMaxConcurrentReconciles = 1
var ReconcileDefaultResyncInterval time.Duration // 0 = disabled (current behavior)
var MakeBeforeBreakTargets = false
var MakeBeforeBreakTargetsTimeout = defaultMakeBeforeBreakTargetsTimeout

func ConfigInit() error {
	cfg, err := awsconfig.LoadDefaultConfig(context.TODO())
	if err != nil {
		return fmt.Errorf("failed to load AWS config: %w", err)
	}
	metadata := NewEC2Metadata(cfg)
	return configInit(cfg, metadata)
}

func configInit(cfg aws.Config, metadata EC2Metadata) error {
	var err error

	DevMode = os.Getenv(DEV_MODE)
	WebhookEnabled = os.Getenv(WEBHOOK_ENABLED)

	VpcID = os.Getenv(CLUSTER_VPC_ID)
	if VpcID == "" {
		VpcID, err = metadata.VpcID()
		if err != nil {
			return fmt.Errorf("vpcId is not specified: %s", err)
		}
	}

	Region = os.Getenv(REGION)
	if Region == "" {
		Region, err = metadata.Region()
		if err != nil {
			return fmt.Errorf("region is not specified: %s", err)
		}
	}

	AccountID = os.Getenv(AWS_ACCOUNT_ID)
	if AccountID == "" {
		AccountID, err = metadata.AccountId()
		if err != nil {
			return fmt.Errorf("account is not specified: %s", err)
		}
	}

	DefaultServiceNetwork = os.Getenv(DEFAULT_SERVICE_NETWORK)

	overrideFlag := os.Getenv(ENABLE_SERVICE_NETWORK_OVERRIDE)
	if strings.ToLower(overrideFlag) == "true" && DefaultServiceNetwork != "" {
		ServiceNetworkOverrideMode = true
	}

	disableTaggingAPI := os.Getenv(DISABLE_TAGGING_SERVICE_API)

	if strings.ToLower(disableTaggingAPI) == "true" {
		DisableTaggingServiceAPI = true
	}

	if strings.ToLower(os.Getenv(DISABLE_CONTROLLER_ID_USER_AGENT)) == "true" {
		DisableControllerIDUserAgent = true
	}

	ClusterName, err = getClusterName(cfg)
	if err != nil {
		return fmt.Errorf("cannot get cluster name: %s", err)
	}

	routeMaxConcurrentReconciles := os.Getenv(ROUTE_MAX_CONCURRENT_RECONCILES)
	if routeMaxConcurrentReconciles != "" {
		routeMaxConcurrentReconcilesInt, err := strconv.Atoi(routeMaxConcurrentReconciles)
		if err != nil {
			return fmt.Errorf("invalid value for ROUTE_MAX_CONCURRENT_RECONCILES: %s", err)
		}
		RouteMaxConcurrentReconciles = routeMaxConcurrentReconcilesInt
	}

	reconcileDefaultResyncInterval := os.Getenv(RECONCILE_DEFAULT_RESYNC_SECONDS)
	if reconcileDefaultResyncInterval != "" {
		reconcileDefaultResyncIntervalInt, err := strconv.Atoi(reconcileDefaultResyncInterval)
		if err != nil {
			return fmt.Errorf("invalid value for RECONCILE_DEFAULT_RESYNC_SECONDS: %s", err)
		}
		// 0 explicitly disables periodic reconciliation.
		// Otherwise, minimum 60 seconds to avoid excessive Lattice API calls.
		// Each reconciliation makes multiple API calls (FindService, ListListeners,
		// ListRules, ListTargetGroups, etc.), so lower values risk throttling.
		if reconcileDefaultResyncIntervalInt != 0 && reconcileDefaultResyncIntervalInt < 60 {
			return fmt.Errorf("RECONCILE_DEFAULT_RESYNC_SECONDS must be 0 (disabled) or at least 60 seconds, got %d", reconcileDefaultResyncIntervalInt)
		}
		ReconcileDefaultResyncInterval = time.Duration(reconcileDefaultResyncIntervalInt) * time.Second
	}

	if strings.ToLower(os.Getenv(ENABLE_MAKE_BEFORE_BREAK_TARGETS)) == "true" {
		MakeBeforeBreakTargets = true
	}
	if v := os.Getenv(MAKE_BEFORE_BREAK_TARGETS_TIMEOUT); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return fmt.Errorf("invalid value for %s: %q, want a positive duration such as 5m", MAKE_BEFORE_BREAK_TARGETS_TIMEOUT, v)
		}
		MakeBeforeBreakTargetsTimeout = d
	}

	return nil
}

// try to find cluster name, search in env then in ec2 instance tags
func getClusterName(cfg aws.Config) (string, error) {
	cn := os.Getenv(CLUSTER_NAME)
	if cn != "" {
		return cn, nil
	}

	// fallback to ec2 instance tags
	ctx := context.TODO()
	imdsClient := imds.NewFromConfig(cfg)

	doc, err := imdsClient.GetInstanceIdentityDocument(ctx, &imds.GetInstanceIdentityDocumentInput{})
	if err != nil {
		return "", err
	}
	instanceId := doc.InstanceID
	region := doc.Region

	ec2Client := ec2.NewFromConfig(cfg, func(o *ec2.Options) {
		o.Region = region
	})

	tagRes, err := ec2Client.DescribeTags(ctx, &ec2.DescribeTagsInput{
		Filters: []ec2types.Filter{{
			Name:   aws.String("resource-id"),
			Values: []string{instanceId},
		}},
	})
	if err != nil {
		return "", err
	}
	for _, tag := range tagRes.Tags {
		if aws.ToString(tag.Key) == "aws:eks:cluster-name" {
			return aws.ToString(tag.Value), nil
		}
	}
	return "", errors.New("not found in env and metadata")
}
