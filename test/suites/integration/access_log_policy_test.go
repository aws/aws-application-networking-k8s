package integration

import (
	"context"
	"fmt"
	"strings"
	"time"

	anaws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	"github.com/aws/aws-application-networking-k8s/pkg/utils"
	arn2 "github.com/aws/aws-sdk-go-v2/aws/arn"
	rgtatypes "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi/types"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	cloudwatchlogs "github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	firehose "github.com/aws/aws-sdk-go-v2/service/firehose"
	firehosetypes "github.com/aws/aws-sdk-go-v2/service/firehose/types"
	iam "github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	resourcegroupstaggingapi "github.com/aws/aws-sdk-go-v2/service/resourcegroupstaggingapi"
	s3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/samber/lo"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1alpha2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	anv1alpha1 "github.com/aws/aws-application-networking-k8s/pkg/apis/applicationnetworking/v1alpha1"
	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	"github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	"github.com/aws/aws-application-networking-k8s/pkg/config"
	"github.com/aws/aws-application-networking-k8s/pkg/model/core"
	"github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
	"github.com/aws/aws-application-networking-k8s/test/pkg/test"
)

var _ = Describe("Access Log Policy", Ordered, func() {
	const (
		testSuite                = "access-log-policy"
		awsResourceNamePrefix    = "eks-gateway-api-access-log-test-"
		k8sResourceName          = "test-access-log-policy"
		k8sResourceName2         = "test-access-log-policy-secondary"
		deliveryStreamRolePolicy = `{
			"Version": "2012-10-17",
			"Statement": [
				{
					"Effect": "Allow",
					"Action": ["s3:PutObject", "s3:GetBucketLocation"],
					"Resource": ["arn:aws:s3:::k8s-test-lattice-bucket/*"]
				}
			]
		}`
		deliveryStreamAssumeRolePolicy = `{
			"Version": "2012-10-17",
			"Statement": [
				{
					"Effect": "Allow",
					"Principal": {
						"Service": "firehose.amazonaws.com"
					},
					"Action": "sts:AssumeRole"
				}
			]
		}`
	)

	var (
		s3Client                                     *s3.Client
		logsClient                                   *cloudwatchlogs.Client
		firehoseClient                               *firehose.Client
		iamClient                                    *iam.Client
		httpDeployment                               *appsv1.Deployment
		grpcDeployment                               *appsv1.Deployment
		httpK8sService                               *corev1.Service
		grpcK8sService                               *corev1.Service
		httpRoute                                    *gwv1.HTTPRoute
		grpcRoute                                    *gwv1.GRPCRoute
		httpRouteWithInvalidServiceNameOverride      *gwv1.HTTPRoute
		httpDeploymentWithInvalidServiceNameOverride *appsv1.Deployment
		httpSvcWithInvalidServiceNameOverride        *corev1.Service
		httpRouteWithValidServiceNameOverride        *gwv1.HTTPRoute
		httpDeploymentWithValidServiceNameOverride   *appsv1.Deployment
		httpSvcWithValidServiceNameOverride          *corev1.Service
		bucketArn                                    string
		logGroupArn                                  string
		logGroup2Arn                                 string
		deliveryStreamArn                            string
		roleArn                                      string
		awsResourceName                              string
		awsCfg                                       = lo.Must(awsconfig.LoadDefaultConfig(context.TODO(), awsconfig.WithRegion(config.Region)))
	)

	BeforeAll(func() {
		awsResourceName = awsResourceNamePrefix + utils.RandomAlphaString(10)

		tags := testFramework.NewTestTags(testSuite)

		// Create S3 Bucket
		s3Client = s3.NewFromConfig(awsCfg)
		_, err := s3Client.CreateBucket(ctx, &s3.CreateBucketInput{
			Bucket: aws.String(awsResourceName),
			CreateBucketConfiguration: &s3types.CreateBucketConfiguration{
				LocationConstraint: s3types.BucketLocationConstraint(config.Region),
			},
		})
		Expect(err).To(BeNil())
		bucketArn = "arn:aws:s3:::" + awsResourceName

		// Tag S3 Bucket
		tagging := &s3types.Tagging{
			TagSet: make([]s3types.Tag, 0),
		}
		for key, value := range tags {
			tagging.TagSet = append(tagging.TagSet, s3types.Tag{
				Key:   aws.String(key),
				Value: aws.String(value),
			})
		}
		putTagsRequest := &s3.PutBucketTaggingInput{
			Bucket:  aws.String(awsResourceName),
			Tagging: tagging,
		}
		_, err = s3Client.PutBucketTagging(ctx, putTagsRequest)
		Expect(err).To(BeNil())

		// Create CloudWatch Log Group
		logsClient = cloudwatchlogs.NewFromConfig(awsCfg)
		_, err = logsClient.CreateLogGroup(ctx, &cloudwatchlogs.CreateLogGroupInput{
			LogGroupName: aws.String(awsResourceName),
			Tags:         tags,
		})
		Expect(err).To(BeNil())
		logGroupArn = fmt.Sprintf("arn:aws:logs:%s:%s:log-group:%s:*", config.Region, config.AccountID, awsResourceName)

		// Create secondary CloudWatch Log Group
		_, err = logsClient.CreateLogGroup(ctx, &cloudwatchlogs.CreateLogGroupInput{
			LogGroupName: aws.String(awsResourceName + "2"),
			Tags:         tags,
		})
		Expect(err).To(BeNil())
		logGroup2Arn = fmt.Sprintf("arn:aws:logs:%s:%s:log-group:%s:*", config.Region, config.AccountID, awsResourceName+"2")

		// Create IAM Role for Firehose Delivery Stream
		iamClient = iam.NewFromConfig(awsCfg)
		var iamTags []iamtypes.Tag
		for key, value := range tags {
			iamTags = append(iamTags, iamtypes.Tag{
				Key:   aws.String(key),
				Value: aws.String(value),
			})
		}
		createRoleOutput, err := iamClient.CreateRole(ctx, &iam.CreateRoleInput{
			RoleName:                 aws.String(awsResourceName),
			AssumeRolePolicyDocument: aws.String(deliveryStreamAssumeRolePolicy),
			Tags:                     iamTags,
		})
		Expect(err).To(BeNil())
		roleArn = *createRoleOutput.Role.Arn

		// Attach S3 permissions to IAM Role
		_, err = iamClient.PutRolePolicy(ctx, &iam.PutRolePolicyInput{
			RoleName:       aws.String(awsResourceName),
			PolicyName:     aws.String("FirehoseS3Permissions"),
			PolicyDocument: aws.String(deliveryStreamRolePolicy),
		})
		Expect(err).To(BeNil())

		// Wait for permissions to propagate
		time.Sleep(30 * time.Second)

		// Create Firehose Delivery Stream
		var firehoseTags []firehosetypes.Tag
		for key, value := range tags {
			firehoseTags = append(firehoseTags, firehosetypes.Tag{
				Key:   aws.String(key),
				Value: aws.String(value),
			})
		}
		firehoseClient = firehose.NewFromConfig(awsCfg)
		_, err = firehoseClient.CreateDeliveryStream(ctx, &firehose.CreateDeliveryStreamInput{
			DeliveryStreamName: aws.String(awsResourceName),
			DeliveryStreamType: firehosetypes.DeliveryStreamTypeDirectPut,
			ExtendedS3DestinationConfiguration: &firehosetypes.ExtendedS3DestinationConfiguration{
				BucketARN: aws.String(bucketArn),
				RoleARN:   aws.String(roleArn),
			},
			Tags: firehoseTags,
		})
		Expect(err).To(BeNil())
		describeDeliveryStreamOutput, err := firehoseClient.DescribeDeliveryStream(ctx, &firehose.DescribeDeliveryStreamInput{
			DeliveryStreamName: aws.String(awsResourceName),
		})
		deliveryStreamArn = *describeDeliveryStreamOutput.DeliveryStreamDescription.DeliveryStreamARN

		// Create HTTP Route, Service, and Deployment
		httpDeployment, httpK8sService = testFramework.NewNginxApp(test.ElasticSearchOptions{
			Name:      k8sResourceName,
			Namespace: k8snamespace,
		})
		httpRoute = testFramework.NewHttpRoute(testGateway, httpK8sService, "Service")
		testFramework.ExpectCreated(ctx, httpRoute, httpDeployment, httpK8sService)

		// Create GRPC Route, Service, and Deployment
		grpcAppOptions := test.GrpcAppOptions{AppName: k8sResourceName, Namespace: k8snamespace}
		grpcDeployment, grpcK8sService = testFramework.NewGrpcBin(grpcAppOptions)
		grpcRouteRules := []gwv1.GRPCRouteRule{
			{
				BackendRefs: []gwv1.GRPCBackendRef{
					{
						BackendRef: gwv1.BackendRef{
							BackendObjectReference: gwv1.BackendObjectReference{
								Name:      gwv1alpha2.ObjectName(grpcK8sService.Name),
								Namespace: lo.ToPtr(gwv1.Namespace(grpcK8sService.Namespace)),
								Kind:      (*gwv1.Kind)(lo.ToPtr("Service")),
								Port:      lo.ToPtr(gwv1.PortNumber(19000)),
							},
						},
					},
				},
			},
		}
		grpcRoute = testFramework.NewGRPCRoute(k8snamespace, testGateway, grpcRouteRules)
		testFramework.ExpectCreated(ctx, grpcRoute, grpcDeployment, grpcK8sService)

		httpDeploymentWithInvalidServiceNameOverride, httpSvcWithInvalidServiceNameOverride = testFramework.NewHttpApp(test.HTTPAppOptions{
			Name:      "invalid-service-name-override-test",
			Namespace: k8snamespace,
		})

		httpRouteWithInvalidServiceNameOverride = testFramework.NewHttpRoute(testGateway, httpSvcWithInvalidServiceNameOverride, "Service")
		httpRouteWithInvalidServiceNameOverride.Annotations = map[string]string{
			"application-networking.k8s.aws/service-name-override": "svc-my-awesome-service",
		}

		httpDeploymentWithValidServiceNameOverride, httpSvcWithValidServiceNameOverride = testFramework.NewHttpApp(test.HTTPAppOptions{
			Name:      "valid-service-name-override-test",
			Namespace: k8snamespace,
		})

		httpRouteWithValidServiceNameOverride = testFramework.NewHttpRoute(testGateway, httpSvcWithValidServiceNameOverride, "Service")
		httpRouteWithValidServiceNameOverride.Annotations = map[string]string{
			"application-networking.k8s.aws/service-name-override": "my-awesome-service",
		}

		testFramework.ExpectCreated(ctx,
			httpDeploymentWithInvalidServiceNameOverride, httpSvcWithInvalidServiceNameOverride, httpRouteWithInvalidServiceNameOverride,
			httpDeploymentWithValidServiceNameOverride, httpSvcWithValidServiceNameOverride, httpRouteWithValidServiceNameOverride)
	})

	It("creation produces an Access Log Subscription for the corresponding Service Network when the targetRef's Kind is Gateway", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		Eventually(func(g Gomega) {
			// Policy status should be Accepted
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionTrue))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonAccepted)))

			// Service Network should have Access Log Subscription with S3 Bucket destination
			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: testServiceNetwork.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(listALSOutput.Items[0].ResourceId).To(BeEquivalentTo(testServiceNetwork.Id))
			g.Expect(*listALSOutput.Items[0].DestinationArn).To(BeEquivalentTo(bucketArn))

			// Access Log Subscription ARN should be in the Access Log Policy's annotations
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSOutput.Items[0].Arn))

			// Access Log Subscription should have default tags and Access Log Policy tag applied
			expectedTags := testFramework.Cloud.DefaultTagsMergedWith(services.Tags{
				lattice.AccessLogPolicyTagKey: alpNamespacedName.String(),
			})
			listTagsInput := &vpclattice.ListTagsForResourceInput{
				ResourceArn: listALSOutput.Items[0].Arn,
			}
			listTagsOutput, err := testFramework.LatticeClient.ListTagsForResource(ctx, listTagsInput)
			g.Expect(err).To(BeNil())
			g.Expect(listTagsOutput.Tags).To(BeEquivalentTo(expectedTags))
		}).Should(Succeed())
	})

	It("creation produces an Access Log Subscription for the corresponding VPC Lattice Service when the targetRef's Kind is HTTPRoute", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "HTTPRoute",
					Name:      gwv1alpha2.ObjectName(httpRoute.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		Eventually(func(g Gomega) {
			// Policy status should be Accepted
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())

			// VPC Lattice Service should have Access Log Subscription with S3 Bucket destination
			latticeService := testFramework.GetVpcLatticeService(ctx, core.NewHTTPRoute(*httpRoute))
			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(listALSOutput.Items[0].ResourceId).To(BeEquivalentTo(latticeService.Id))
			g.Expect(*listALSOutput.Items[0].DestinationArn).To(BeEquivalentTo(bucketArn))

			// Access Log Subscription ARN should be in the Access Log Policy's annotations
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSOutput.Items[0].Arn))

			// Access Log Subscription should have default tags and Access Log Policy tag applied
			expectedTags := testFramework.Cloud.DefaultTagsMergedWith(services.Tags{
				lattice.AccessLogPolicyTagKey: alpNamespacedName.String(),
			})
			listTagsInput := &vpclattice.ListTagsForResourceInput{
				ResourceArn: listALSOutput.Items[0].Arn,
			}
			listTagsOutput, err := testFramework.LatticeClient.ListTagsForResource(ctx, listTagsInput)
			g.Expect(err).To(BeNil())
			g.Expect(listTagsOutput.Tags).To(BeEquivalentTo(expectedTags))
		}).Should(Succeed())
	})

	It("creation produces an Access Log Subscription for the corresponding VPC Lattice Service when the targetRef's Kind is GRPCRoute", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "GRPCRoute",
					Name:      gwv1alpha2.ObjectName(grpcRoute.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		Eventually(func(g Gomega) {
			// Policy status should be Accepted
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())

			// VPC Lattice Service should have Access Log Subscription with S3 Bucket destination
			latticeService := testFramework.GetVpcLatticeService(ctx, core.NewGRPCRoute(*grpcRoute))
			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(listALSOutput.Items[0].ResourceId).To(BeEquivalentTo(latticeService.Id))
			g.Expect(*listALSOutput.Items[0].DestinationArn).To(BeEquivalentTo(bucketArn))

			// Access Log Subscription ARN should be in the Access Log Policy's annotations
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSOutput.Items[0].Arn))

			// Access Log Subscription should have default tags and Access Log Policy tag applied
			expectedTags := testFramework.Cloud.DefaultTagsMergedWith(services.Tags{
				lattice.AccessLogPolicyTagKey: alpNamespacedName.String(),
			})
			listTagsInput := &vpclattice.ListTagsForResourceInput{
				ResourceArn: listALSOutput.Items[0].Arn,
			}
			listTagsOutput, err := testFramework.LatticeClient.ListTagsForResource(ctx, listTagsInput)
			g.Expect(err).To(BeNil())
			g.Expect(listTagsOutput.Tags).To(BeEquivalentTo(expectedTags))
		}).Should(Succeed())
	})

	It("creation produces Access Log Subscriptions with Bucket, Log Group, and Delivery Stream destinations on the same targetRef", func() {
		// Create Access Log Policy for S3 Bucket
		s3AccessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName + "-bucket",
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, s3AccessLogPolicy)

		// Create Access Log Policy for CloudWatch Log Group
		cwAccessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName + "-log-group",
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(logGroupArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, cwAccessLogPolicy)

		// Create Access Log Policy for Firehose Delivery Stream
		fhAccessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName + "-delivery-stream",
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(deliveryStreamArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, fhAccessLogPolicy)

		// Service Network should have Access Log Subscription for each destination type
		Eventually(func(g Gomega) {
			output, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: testServiceNetwork.Arn,
			})
			g.Expect(err).To(BeNil())
			g.Expect(len(output.Items)).To(BeEquivalentTo(3))

			getDestinationArn := func(s types.AccessLogSubscriptionSummary) string {
				return *s.DestinationArn
			}

			g.Expect(output.Items).To(ContainElement(WithTransform(getDestinationArn, Equal(bucketArn))))
			g.Expect(output.Items).To(ContainElement(WithTransform(getDestinationArn, Equal(logGroupArn))))
			g.Expect(output.Items).To(ContainElement(WithTransform(getDestinationArn, Equal(deliveryStreamArn))))
		}).Should(Succeed())

		// Every Access Log Policy status should be Accepted
		for _, accessLogPolicy := range []*anv1alpha1.AccessLogPolicy{s3AccessLogPolicy, cwAccessLogPolicy} {
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			Expect(err).To(BeNil())
			Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionTrue))
			Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(1))
			Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonAccepted)))
		}
	})

	It("creation sets Access Log Policy status to Conflicted when creating a new policy for the same targetRef and destination type", func() {
		accessLogPolicy1 := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName + "-1",
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy1)

		accessLogPolicy2 := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName + "-2",
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy2)

		// Policy status should be Conflicted
		Eventually(func(g Gomega) {
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy2.Name,
				Namespace: accessLogPolicy2.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonConflicted)))
		}).Should(Succeed())
	})

	It("creation sets Access Log Policy status to Invalid when the destination does not exist", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn + "foo"),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		// Policy status should be Invalid
		Eventually(func(g Gomega) {
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonInvalid)))
		}).Should(Succeed())
	})

	It("creation sets Access Log Policy status to Invalid when the targetRef's Group is not gateway.networking.k8s.io", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     "invalid",
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		// Policy status should be Invalid
		Eventually(func(g Gomega) {
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonInvalid)))
		}).Should(Succeed())
	})

	It("creation sets Access Log Policy status to Invalid when the targetRef's Kind is not Gateway, HTTPRoute, or GRPCRoute", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Service",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		// Policy status should be Invalid
		Eventually(func(g Gomega) {
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonInvalid)))
		}).Should(Succeed())
	})

	It("update properly changes or replaces Access Log Subscription and sets Access Log Policy status", func() {
		originalAlsArn := ""
		currentAlsArn := ""
		expectedGeneration := 1
		latticeService := testFramework.GetVpcLatticeService(ctx, core.NewHTTPRoute(gwv1.HTTPRoute(*httpRoute)))
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(logGroupArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		alpNamespacedName := apitypes.NamespacedName{
			Name:      accessLogPolicy.Name,
			Namespace: accessLogPolicy.Namespace,
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		Eventually(func(g Gomega) {
			// Policy status should be Accepted
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())

			// Service Network should have 1 Access Log Subscription with CloudWatch Log Group destination
			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: testServiceNetwork.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(listALSOutput.Items[0].ResourceId).To(BeEquivalentTo(testServiceNetwork.Id))
			g.Expect(*listALSOutput.Items[0].DestinationArn).To(BeEquivalentTo(logGroupArn))

			// Access Log Subscription ARN should be in the Access Log Policy's annotations
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSOutput.Items[0].Arn))

			currentAlsArn = alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]
			originalAlsArn = alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]
		}).Should(Succeed())

		// Update to different destination of same type
		alp := &anv1alpha1.AccessLogPolicy{}
		err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
		Expect(err).To(BeNil())
		alp.Spec.DestinationArn = aws.String(logGroup2Arn)
		testFramework.ExpectUpdated(ctx, alp)
		expectedGeneration = expectedGeneration + 1

		Eventually(func(g Gomega) {
			// Policy status should be Accepted
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionTrue))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonAccepted)))

			// Service Network should have 1 Access Log Subscription with updated CloudWatch Log Group destination
			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: testServiceNetwork.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(listALSOutput.Items[0].ResourceId).To(BeEquivalentTo(testServiceNetwork.Id))
			g.Expect(*listALSOutput.Items[0].DestinationArn).To(BeEquivalentTo(logGroup2Arn))

			// Access Log Subscription ARN should be unchanged
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSOutput.Items[0].Arn))
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(originalAlsArn))

			// Access Log Subscription should have default tags and Access Log Policy tag applied
			expectedTags := testFramework.Cloud.DefaultTagsMergedWith(services.Tags{
				lattice.AccessLogPolicyTagKey: alpNamespacedName.String(),
			})
			listTagsInput := &vpclattice.ListTagsForResourceInput{
				ResourceArn: listALSOutput.Items[0].Arn,
			}
			listTagsOutput, err := testFramework.LatticeClient.ListTagsForResource(ctx, listTagsInput)
			g.Expect(err).To(BeNil())
			g.Expect(listTagsOutput.Tags).To(BeEquivalentTo(expectedTags))
		}).Should(Succeed())

		// Update to different destination of different type
		alp = &anv1alpha1.AccessLogPolicy{}
		err = testFramework.Client.Get(ctx, alpNamespacedName, alp)
		Expect(err).To(BeNil())
		alp.Spec.DestinationArn = aws.String(bucketArn)
		testFramework.ExpectUpdated(ctx, alp)
		expectedGeneration = expectedGeneration + 1

		Eventually(func(g Gomega) {
			// Policy status should be Accepted
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionTrue))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonAccepted)))

			// Service Network should only have 1 Access Log Subscription, with S3 Bucket destination
			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: testServiceNetwork.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(listALSOutput.Items[0].ResourceId).To(BeEquivalentTo(testServiceNetwork.Id))
			g.Expect(*listALSOutput.Items[0].DestinationArn).To(BeEquivalentTo(bucketArn))

			// New Access Log Subscription ARN should be in the Access Log Policy's annotations
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSOutput.Items[0].Arn))
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).ToNot(BeEquivalentTo(originalAlsArn))
			currentAlsArn = alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]

			// New Access Log Subscription should have default tags and Access Log Policy tag applied
			expectedTags := testFramework.Cloud.DefaultTagsMergedWith(services.Tags{
				lattice.AccessLogPolicyTagKey: alpNamespacedName.String(),
			})
			listTagsInput := &vpclattice.ListTagsForResourceInput{
				ResourceArn: listALSOutput.Items[0].Arn,
			}
			listTagsOutput, err := testFramework.LatticeClient.ListTagsForResource(ctx, listTagsInput)
			g.Expect(err).To(BeNil())
			g.Expect(listTagsOutput.Tags).To(BeEquivalentTo(expectedTags))
		}).Should(Succeed())

		// Update to different targetRef
		alp = &anv1alpha1.AccessLogPolicy{}
		err = testFramework.Client.Get(ctx, alpNamespacedName, alp)
		Expect(err).To(BeNil())
		alp.Spec.TargetRef = &gwv1alpha2.NamespacedPolicyTargetReference{
			Group:     gwv1.GroupName,
			Kind:      "HTTPRoute",
			Name:      gwv1alpha2.ObjectName(httpRoute.Name),
			Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
		}
		testFramework.ExpectUpdated(ctx, alp)
		expectedGeneration = expectedGeneration + 1

		Eventually(func(g Gomega) {
			// Policy status should be Accepted
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionTrue))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonAccepted)))

			// Service Network should have 0 Access Log Subscriptions
			listALSForSNInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: testServiceNetwork.Arn,
			}
			listALSForSNOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSForSNInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSForSNOutput.Items)).To(BeEquivalentTo(0))

			// VPC Lattice Service should have 1 Access Log Subscription, with S3 Bucket destination
			listALSForSvcInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			}
			listALSForSvcOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSForSvcInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSForSvcOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(*listALSForSvcOutput.Items[0].DestinationArn).To(BeEquivalentTo(bucketArn))
			g.Expect(listALSForSvcOutput.Items[0].ResourceId).To(BeEquivalentTo(latticeService.Id))

			// New Access Log Subscription ARN should be in the Access Log Policy's annotations
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSForSvcOutput.Items[0].Arn))
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).ToNot(BeEquivalentTo(originalAlsArn))
			currentAlsArn = alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]

			// New Access Log Subscription should have default tags and Access Log Policy tag applied
			expectedTags := testFramework.Cloud.DefaultTagsMergedWith(services.Tags{
				lattice.AccessLogPolicyTagKey: alpNamespacedName.String(),
			})
			listTagsInput := &vpclattice.ListTagsForResourceInput{
				ResourceArn: listALSForSvcOutput.Items[0].Arn,
			}
			listTagsOutput, err := testFramework.LatticeClient.ListTagsForResource(ctx, listTagsInput)
			g.Expect(err).To(BeNil())
			g.Expect(listTagsOutput.Tags).To(BeEquivalentTo(expectedTags))
		}).Should(Succeed())

		// Update to destination that does not exist
		alp = &anv1alpha1.AccessLogPolicy{}
		err = testFramework.Client.Get(ctx, alpNamespacedName, alp)
		Expect(err).To(BeNil())
		alp.Spec.DestinationArn = aws.String(bucketArn + "doesnotexist")
		testFramework.ExpectUpdated(ctx, alp)
		expectedGeneration = expectedGeneration + 1

		Eventually(func(g Gomega) {
			// Policy status should be Invalid
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonInvalid)))

			// VPC Lattice Service should still have previous Access Log Subscription
			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(listALSOutput.Items[0].ResourceId).To(BeEquivalentTo(latticeService.Id))
			g.Expect(*listALSOutput.Items[0].DestinationArn).To(BeEquivalentTo(bucketArn))

			// Same Access Log Subscription ARN should be in the Access Log Policy's annotations
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSOutput.Items[0].Arn))
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(currentAlsArn))
		}).Should(Succeed())

		// Update to targetRef that does not exist
		alp = &anv1alpha1.AccessLogPolicy{}
		err = testFramework.Client.Get(ctx, alpNamespacedName, alp)
		Expect(err).To(BeNil())
		alp.Spec.DestinationArn = aws.String(bucketArn)
		alp.Spec.TargetRef = &gwv1alpha2.NamespacedPolicyTargetReference{
			Group:     gwv1.GroupName,
			Kind:      "Gateway",
			Name:      "doesnotexist",
			Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
		}
		testFramework.ExpectUpdated(ctx, alp)
		expectedGeneration = expectedGeneration + 1

		Eventually(func(g Gomega) {
			// Policy status should be TargetNotFound
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonTargetNotFound)))

			// VPC Lattice Service should still have previous Access Log Subscription
			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(listALSOutput.Items[0].ResourceId).To(BeEquivalentTo(latticeService.Id))
			g.Expect(*listALSOutput.Items[0].DestinationArn).To(BeEquivalentTo(bucketArn))

			// Same Access Log Subscription ARN should be in the Access Log Policy's annotations
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSOutput.Items[0].Arn))
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(currentAlsArn))
		}).Should(Succeed())

		// Update to targetRef with wrong namespace
		alp = &anv1alpha1.AccessLogPolicy{}
		err = testFramework.Client.Get(ctx, alpNamespacedName, alp)
		Expect(err).To(BeNil())
		alp.Spec.DestinationArn = aws.String(bucketArn)
		alp.Spec.TargetRef.Namespace = (*gwv1alpha2.Namespace)(aws.String("invalid"))
		testFramework.ExpectUpdated(ctx, alp)
		expectedGeneration = expectedGeneration + 1

		Eventually(func(g Gomega) {
			// Policy status should be Invalid
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonInvalid)))

			// VPC Lattice Service should still have previous Access Log Subscription
			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(listALSOutput.Items[0].ResourceId).To(BeEquivalentTo(latticeService.Id))
			g.Expect(*listALSOutput.Items[0].DestinationArn).To(BeEquivalentTo(bucketArn))

			// Same Access Log Subscription ARN should be in the Access Log Policy's annotations
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSOutput.Items[0].Arn))
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(currentAlsArn))
		}).Should(Succeed())

		// Create second Access Log Policy for original destination
		accessLogPolicy2 := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName2,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(logGroupArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "HTTPRoute",
					Name:      gwv1alpha2.ObjectName(httpRoute.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy2)

		Eventually(func(g Gomega) {
			// Policy status should be Accepted
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy2.Name,
				Namespace: accessLogPolicy2.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionTrue))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonAccepted)))
		}).Should(Succeed())

		// Attempt to update first Access Log Policy to use the original destination
		alp = &anv1alpha1.AccessLogPolicy{}
		err = testFramework.Client.Get(ctx, alpNamespacedName, alp)
		Expect(err).To(BeNil())
		alp.Spec = anv1alpha1.AccessLogPolicySpec{
			DestinationArn: aws.String(logGroupArn),
			TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
				Group:     gwv1.GroupName,
				Kind:      "HTTPRoute",
				Name:      gwv1alpha2.ObjectName(httpRoute.Name),
				Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
			},
		}
		testFramework.ExpectUpdated(ctx, alp)
		expectedGeneration = expectedGeneration + 1

		Eventually(func(g Gomega) {
			// Policy status should be Conflicted
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonConflicted)))

			// VPC Lattice Service should now have the old and new Access Log Subscriptions
			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(2))

			// Same Access Log Subscription ARN should be in the first Access Log Policy's annotations
			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(currentAlsArn))
		}).Should(Succeed())
	})

	It("deletion removes the Access Log Subscription for the corresponding Service Network when the targetRef's Kind is Gateway", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		Eventually(func(g Gomega) {
			// Service Network should have an Access Log Subscription
			output, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: testServiceNetwork.Arn,
			})
			g.Expect(err).To(BeNil())
			g.Expect(len(output.Items)).To(BeEquivalentTo(1))
		}).Should(Succeed())

		testFramework.ExpectDeleted(ctx, accessLogPolicy)

		// Wait a moment for eventual consistency
		time.Sleep(1 * time.Second)

		Eventually(func(g Gomega) {
			// Service Network should no longer have an Access Log Subscription
			output, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: testServiceNetwork.Arn,
			})
			g.Expect(err).To(BeNil())
			g.Expect(len(output.Items)).To(BeEquivalentTo(0))
		}).Should(Succeed())
	})

	It("deletion removes the Access Log Subscription for the corresponding VPC Lattice Service when the targetRef's Kind is HTTPRoute", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "HTTPRoute",
					Name:      gwv1alpha2.ObjectName(httpRoute.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		latticeService := testFramework.GetVpcLatticeService(ctx, core.NewHTTPRoute(gwv1.HTTPRoute(*httpRoute)))

		Eventually(func(g Gomega) {
			// VPC Lattice Service should have an Access Log Subscription
			output, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			})
			g.Expect(err).To(BeNil())
			g.Expect(len(output.Items)).To(BeEquivalentTo(1))
		}).Should(Succeed())

		testFramework.ExpectDeleted(ctx, accessLogPolicy)

		// Wait a moment for eventual consistency
		time.Sleep(1 * time.Second)

		Eventually(func(g Gomega) {
			// VPC Lattice Service should no longer have an Access Log Subscription
			output, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			})
			g.Expect(err).To(BeNil())
			g.Expect(len(output.Items)).To(BeEquivalentTo(0))
		}).Should(Succeed())
	})

	It("deletion removes the Access Log Subscription for the corresponding VPC Lattice Service when the targetRef's Kind is GRPCRoute", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "GRPCRoute",
					Name:      gwv1alpha2.ObjectName(grpcRoute.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		latticeService := testFramework.GetVpcLatticeService(ctx, core.NewGRPCRoute(*grpcRoute))

		Eventually(func(g Gomega) {
			// VPC Lattice Service should have an Access Log Subscription
			output, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			})
			g.Expect(err).To(BeNil())
			g.Expect(len(output.Items)).To(BeEquivalentTo(1))
		}).Should(Succeed())

		testFramework.ExpectDeleted(ctx, accessLogPolicy)

		// Wait a moment for eventual consistency
		time.Sleep(1 * time.Second)

		Eventually(func(g Gomega) {
			// VPC Lattice Service should no longer have an Access Log Subscription
			output, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			})
			g.Expect(err).To(BeNil())
			g.Expect(len(output.Items)).To(BeEquivalentTo(0))
		}).Should(Succeed())
	})

	It("status is updated when targetRef is deleted and recreated", func() {
		// Create HTTPRoute, Service, and Deployment
		deployment, k8sService := testFramework.NewNginxApp(test.ElasticSearchOptions{
			Name:      k8sResourceName2,
			Namespace: k8snamespace,
		})
		route := testFramework.NewHttpRoute(testGateway, k8sService, "Service")
		route.Name = "test-access-log-policies"
		testFramework.ExpectCreated(ctx, route, deployment, k8sService)

		// Delete HTTPRoute, Service, and Deployment
		defer func() {
			testFramework.ExpectDeletedThenNotFound(ctx, route, k8sService, deployment)
		}()

		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName,
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "HTTPRoute",
					Name:      gwv1alpha2.ObjectName(route.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)
		expectedGeneration := 1
		alpNamespacedName := apitypes.NamespacedName{
			Name:      accessLogPolicy.Name,
			Namespace: accessLogPolicy.Namespace,
		}

		latticeService := testFramework.GetVpcLatticeService(ctx, core.NewHTTPRoute(gwv1.HTTPRoute(*route)))

		Eventually(func(g Gomega) {
			// VPC Lattice Service should have an Access Log Subscription
			output, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: latticeService.Arn,
			})
			g.Expect(err).To(BeNil())
			g.Expect(len(output.Items)).To(BeEquivalentTo(1))
		}).Should(Succeed())

		// Delete HTTPRoute
		testFramework.ExpectDeletedThenNotFound(ctx, route)

		Eventually(func(g Gomega) {
			// Policy status should be TargetNotFound
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonTargetNotFound)))
		}).Should(Succeed())

		// Recreate HTTPRoute
		route = testFramework.NewHttpRoute(testGateway, k8sService, "Service")
		route.Name = "test-access-log-policies"
		testFramework.ExpectCreated(ctx, route)

		var originalALSArn string
		Eventually(func(g Gomega) {
			// Policy status should be Accepted
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionTrue))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonAccepted)))
			originalALSArn = alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]
		}).Should(Succeed())

		// Delete HTTPRoute
		testFramework.ExpectDeletedThenNotFound(ctx, route)

		// Change ALP destination type
		alp := &anv1alpha1.AccessLogPolicy{}
		err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
		Expect(err).To(BeNil())
		alp.Spec.DestinationArn = aws.String(logGroupArn)
		testFramework.ExpectUpdated(ctx, alp)
		expectedGeneration = expectedGeneration + 1

		Eventually(func(g Gomega) {
			// Policy status should be TargetNotFound
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonTargetNotFound)))
		}).Should(Succeed())

		// Recreate HTTPRoute
		route = testFramework.NewHttpRoute(testGateway, k8sService, "Service")
		route.Name = "test-access-log-policies"
		testFramework.ExpectCreated(ctx, route)

		var newALSArn string
		Eventually(func(g Gomega) {
			// Policy status should be Accepted
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionTrue))
			g.Expect(alp.Status.Conditions[0].ObservedGeneration).To(BeEquivalentTo(expectedGeneration))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonAccepted)))

			// Changing destination type should have resulted in ALS replacement
			newALSArn = alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]
			g.Expect(newALSArn).ToNot(BeEquivalentTo(originalALSArn))
		}).Should(Succeed())
	})

	It("AccessLogPolicy with additional tags creates Access Log Subscription with additional tags", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      k8sResourceName + "-additional-tags",
				Namespace: k8snamespace,
				Annotations: map[string]string{
					"application-networking.k8s.aws/tags": "Environment=Dev,Project=MyApp,Team=Platform,CostCenter=12345",
				},
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "Gateway",
					Name:      gwv1alpha2.ObjectName(testGateway.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		Eventually(func(g Gomega) {
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: testServiceNetwork.Arn,
			})
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeNumerically(">", 0))

			var targetALS *types.AccessLogSubscriptionSummary
			for i, als := range listALSOutput.Items {
				if *als.DestinationArn == bucketArn {
					targetALS = &listALSOutput.Items[i]
					break
				}
			}
			g.Expect(targetALS).ToNot(BeNil())

			alsTags, err := testFramework.Cloud.Tagging().GetTagsForArns(ctx, []string{*targetALS.Arn})
			g.Expect(err).To(BeNil())
			alsTagsMap := alsTags[*targetALS.Arn]

			g.Expect(alsTagsMap).To(HaveKeyWithValue("Environment", "Dev"))
			g.Expect(alsTagsMap).To(HaveKeyWithValue("Project", "MyApp"))
			g.Expect(alsTagsMap).To(HaveKeyWithValue("Team", "Platform"))
			g.Expect(alsTagsMap).To(HaveKeyWithValue("CostCenter", "12345"))
		}).Should(Succeed())

		err := testFramework.Get(ctx, client.ObjectKeyFromObject(accessLogPolicy), accessLogPolicy)
		Expect(err).To(BeNil())

		accessLogPolicy.Annotations["application-networking.k8s.aws/tags"] = "Environment=Prod,Project=MyApp,Team=Platform,application-networking.k8s.aws/ManagedBy=test-override"

		testFramework.ExpectUpdated(ctx, accessLogPolicy)

		Eventually(func(g Gomega) {
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: testServiceNetwork.Arn,
			})
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeNumerically(">", 0))

			// Find the access log subscription for our policy
			var targetALS *types.AccessLogSubscriptionSummary
			for i, als := range listALSOutput.Items {
				if *als.DestinationArn == bucketArn {
					targetALS = &listALSOutput.Items[i]
					break
				}
			}
			g.Expect(targetALS).ToNot(BeNil())

			alsTags, err := testFramework.Cloud.Tagging().GetTagsForArns(ctx, []string{*targetALS.Arn})
			g.Expect(err).To(BeNil())
			alsTagsMap := alsTags[*targetALS.Arn]

			g.Expect(alsTagsMap).To(HaveKeyWithValue("Environment", "Prod"))
			g.Expect(alsTagsMap).To(HaveKeyWithValue("Project", "MyApp"))
			g.Expect(alsTagsMap).To(HaveKeyWithValue("Team", "Platform"))
			g.Expect(alsTagsMap).ToNot(HaveKey("CostCenter"))

			g.Expect(alsTagsMap).ToNot(HaveKeyWithValue(pkg_aws.TagManagedBy, "test-override"))
			g.Expect(alsTagsMap).To(HaveKeyWithValue(pkg_aws.TagManagedBy, fmt.Sprintf("%s/%s/%s", testFramework.Cloud.Config().AccountId, testFramework.Cloud.Config().ClusterName, testFramework.Cloud.Config().VpcId)))
		}).Should(Succeed())
	})

	It("creates Access Log Subscription for HTTPRoute with service name override", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "access-log-policy-service-name-override",
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "HTTPRoute",
					Name:      gwv1alpha2.ObjectName(httpRouteWithValidServiceNameOverride.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		Eventually(func(g Gomega) {
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())
			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionTrue))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonAccepted)))

			customLatticeService := testFramework.GetVpcLatticeService(ctx, core.NewHTTPRoute(*httpRouteWithValidServiceNameOverride))
			g.Expect(*customLatticeService.Name).To(Equal("my-awesome-service"))

			listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
				ResourceIdentifier: customLatticeService.Arn,
			}
			listALSOutput, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, listALSInput)
			g.Expect(err).To(BeNil())
			g.Expect(len(listALSOutput.Items)).To(BeEquivalentTo(1))
			g.Expect(listALSOutput.Items[0].ResourceId).To(BeEquivalentTo(customLatticeService.Id))
			g.Expect(*listALSOutput.Items[0].DestinationArn).To(BeEquivalentTo(bucketArn))

			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey]).To(BeEquivalentTo(*listALSOutput.Items[0].Arn))

			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionResourceNameAnnotationKey]).To(Equal("my-awesome-service"))
		}).Should(Succeed())
	})

	It("supports changing targetRef HTTPRoute with invalid service name override to valid service name override", func() {
		accessLogPolicy := &anv1alpha1.AccessLogPolicy{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "access-log-policy-recovery-test",
				Namespace: k8snamespace,
			},
			Spec: anv1alpha1.AccessLogPolicySpec{
				DestinationArn: aws.String(bucketArn),
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
					Group:     gwv1.GroupName,
					Kind:      "HTTPRoute",
					Name:      gwv1alpha2.ObjectName(httpRouteWithInvalidServiceNameOverride.Name),
					Namespace: (*gwv1alpha2.Namespace)(aws.String(k8snamespace)),
				},
			},
		}
		testFramework.ExpectCreated(ctx, accessLogPolicy)

		Eventually(func(g Gomega) {
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())

			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionFalse))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonInvalid)))
		}).Should(Succeed())

		err := testFramework.Get(ctx, client.ObjectKeyFromObject(accessLogPolicy), accessLogPolicy)
		Expect(err).To(BeNil())
		accessLogPolicy.Spec.TargetRef.Name = gwv1alpha2.ObjectName(httpRouteWithValidServiceNameOverride.Name)
		testFramework.ExpectUpdated(ctx, accessLogPolicy)

		Eventually(func(g Gomega) {
			alpNamespacedName := apitypes.NamespacedName{
				Name:      accessLogPolicy.Name,
				Namespace: accessLogPolicy.Namespace,
			}
			alp := &anv1alpha1.AccessLogPolicy{}
			err := testFramework.Client.Get(ctx, alpNamespacedName, alp)
			g.Expect(err).To(BeNil())

			g.Expect(len(alp.Status.Conditions)).To(BeEquivalentTo(1))
			g.Expect(alp.Status.Conditions[0].Type).To(BeEquivalentTo(string(gwv1.PolicyConditionAccepted)))
			g.Expect(alp.Status.Conditions[0].Status).To(BeEquivalentTo(metav1.ConditionTrue))
			g.Expect(alp.Status.Conditions[0].Reason).To(BeEquivalentTo(string(gwv1.PolicyReasonAccepted)))

			validLatticeService := testFramework.GetVpcLatticeService(ctx, core.NewHTTPRoute(*httpRouteWithValidServiceNameOverride))
			g.Expect(*validLatticeService.Name).To(Equal("my-awesome-service"))

			g.Expect(alp.Annotations[anv1alpha1.AccessLogSubscriptionResourceNameAnnotationKey]).To(Equal("my-awesome-service"))
		}).Should(Succeed())
	})

	It("does not attach to or remove subscriptions of a VPC Lattice Service of another namespace", func() {
		victimName := "alp-xns-victim-" + utils.RandomAlphaString(8)
		svcResp, err := testFramework.LatticeClient.CreateService(ctx, &vpclattice.CreateServiceInput{
			Name: aws.String(victimName),
			Tags: testFramework.Cloud.DefaultTagsMergedWith(services.Tags{
				lattice.K8SRouteNamespaceKey: k8snamespace + "-victim",
			}),
		})
		Expect(err).To(BeNil())
		alsResp, err := testFramework.LatticeClient.CreateAccessLogSubscription(ctx, &vpclattice.CreateAccessLogSubscriptionInput{
			ResourceIdentifier: svcResp.Arn,
			DestinationArn:     aws.String(bucketArn),
			Tags: testFramework.Cloud.DefaultTagsMergedWith(services.Tags{
				lattice.AccessLogPolicyTagKey: k8snamespace + "-victim/policy",
			}),
		})
		Expect(err).To(BeNil())
		DeferCleanup(func() {
			testFramework.LatticeClient.DeleteAccessLogSubscription(ctx, &vpclattice.DeleteAccessLogSubscriptionInput{
				AccessLogSubscriptionIdentifier: alsResp.Arn,
			})
			_, err := testFramework.LatticeClient.DeleteService(ctx, &vpclattice.DeleteServiceInput{ServiceIdentifier: svcResp.Id})
			Expect(err).To(BeNil())
		})
		expectVictimUnchanged := func() {
			Consistently(func(g Gomega) {
				out, err := testFramework.LatticeClient.ListAccessLogSubscriptions(ctx, &vpclattice.ListAccessLogSubscriptionsInput{
					ResourceIdentifier: svcResp.Arn,
				})
				g.Expect(err).To(BeNil())
				g.Expect(out.Items).To(HaveLen(1))
				g.Expect(out.Items[0].Arn).To(Equal(alsResp.Arn))
			}).WithTimeout(30 * time.Second).WithPolling(5 * time.Second).Should(Succeed())
		}
		newPolicy := func(name, routeName string, annotations map[string]string) *anv1alpha1.AccessLogPolicy {
			alp := &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: k8snamespace, Annotations: annotations},
				Spec: anv1alpha1.AccessLogPolicySpec{
					DestinationArn: aws.String(bucketArn),
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Group: gwv1.GroupName,
						Kind:  "HTTPRoute",
						Name:  gwv1alpha2.ObjectName(routeName),
					},
				},
			}
			testFramework.ExpectCreated(ctx, alp)
			return alp
		}
		decoy := testFramework.NewHttpRoute(testGateway, httpK8sService, "Service")
		decoy.Name = "alp-xns-decoy"
		decoy.Annotations = map[string]string{"application-networking.k8s.aws/service-name-override": victimName}
		testFramework.ExpectCreated(ctx, decoy)
		DeferCleanup(func() { testFramework.ExpectDeletedThenNotFound(ctx, decoy) })
		newPolicy("alp-xns-override", decoy.Name, nil)
		expectVictimUnchanged()

		// The recorded subscription annotation is user-editable.
		forged := map[string]string{anv1alpha1.AccessLogSubscriptionAnnotationKey: *alsResp.Arn}
		alp := newPolicy("alp-xns-forged", httpRoute.Name, forged)
		expectVictimUnchanged()

		Eventually(func(g Gomega) {
			g.Expect(testFramework.Client.Get(ctx, client.ObjectKeyFromObject(alp), alp)).To(Succeed())
			alp.Annotations[anv1alpha1.AccessLogSubscriptionAnnotationKey] = *alsResp.Arn
			g.Expect(testFramework.Client.Update(ctx, alp)).To(Succeed())
		}).Should(Succeed())
		testFramework.ExpectDeletedThenNotFound(ctx, alp)
		expectVictimUnchanged()
	})

	AfterEach(func() {
		// Delete Access Log Policies in test namespace
		alps := &anv1alpha1.AccessLogPolicyList{}
		err := testFramework.Client.List(ctx, alps, client.InNamespace(k8snamespace))
		Expect(err).To(BeNil())
		for _, alp := range alps.Items {
			testFramework.ExpectDeletedThenNotFound(ctx, &alp)
		}
	})

	AfterAll(func() {
		// Delete Kubernetes Routes, Services, and Deployments
		testFramework.ExpectDeletedThenNotFound(ctx,
			httpRoute,
			grpcRoute,
			httpRouteWithInvalidServiceNameOverride,
			httpRouteWithValidServiceNameOverride,
			httpK8sService,
			grpcK8sService,
			httpSvcWithInvalidServiceNameOverride,
			httpSvcWithValidServiceNameOverride,
			httpDeployment,
			grpcDeployment,
			httpDeploymentWithInvalidServiceNameOverride,
			httpDeploymentWithValidServiceNameOverride,
		)

		// Find all AWS resources created in tests
		// This does not include IAM Roles because they are not supported in the Tagging API
		var tagFilters []rgtatypes.TagFilter
		for key, value := range testFramework.NewTestTags(testSuite) {
			tagFilters = append(tagFilters, rgtatypes.TagFilter{
				Key:    aws.String(key),
				Values: []string{value},
			})
		}
		rgClient := resourcegroupstaggingapi.NewFromConfig(awsCfg)
		getResourcesInput := &resourcegroupstaggingapi.GetResourcesInput{
			TagFilters: tagFilters,
		}
		getResourcesResult, err := rgClient.GetResources(ctx, getResourcesInput)
		Expect(err).ToNot(HaveOccurred())

		for _, mapping := range getResourcesResult.ResourceTagMappingList {
			arn, err := arn2.Parse(*mapping.ResourceARN)
			Expect(err).ToNot(HaveOccurred())

			switch arn.Service {
			case "s3":
				bucketName := aws.String(arn.Resource)
				output, err := s3Client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{
					Bucket: bucketName,
				})
				Expect(err).To(BeNil())
				for _, object := range output.Contents {
					_, err := s3Client.DeleteObject(ctx, &s3.DeleteObjectInput{
						Bucket: bucketName,
						Key:    object.Key,
					})
					Expect(err).To(BeNil())
				}
				_, err = s3Client.DeleteBucket(ctx, &s3.DeleteBucketInput{
					Bucket: bucketName,
				})
				Expect(err).To(BeNil())
			case "logs":
				logGroupName := strings.Split(arn.Resource, ":")[1]
				_, err = logsClient.DeleteLogGroup(ctx, &cloudwatchlogs.DeleteLogGroupInput{
					LogGroupName: aws.String(logGroupName),
				})
				Expect(err).To(BeNil())
			case "firehose":
				deliveryStreamName := strings.Split(arn.Resource, "/")[1]
				Eventually(func() (string, error) {
					describeInput := &firehose.DescribeDeliveryStreamInput{
						DeliveryStreamName: aws.String(deliveryStreamName),
					}
					describeOutput, err := firehoseClient.DescribeDeliveryStream(ctx, describeInput)
					if err != nil {
						return "", err
					}

					status := string(describeOutput.DeliveryStreamDescription.DeliveryStreamStatus)
					if describeOutput.DeliveryStreamDescription.DeliveryStreamStatus != firehosetypes.DeliveryStreamStatusActive {
						return status, fmt.Errorf("expected status to be ACTIVE, got %s", status)
					}

					_, err = firehoseClient.DeleteDeliveryStream(ctx, &firehose.DeleteDeliveryStreamInput{
						DeliveryStreamName: aws.String(deliveryStreamName),
					})
					return status, err
				}, 5*time.Minute, time.Minute).Should(Equal(string(firehosetypes.DeliveryStreamStatusActive)))
			default:
				Fail(fmt.Sprintf("Unknown service type %s", arn.Service))
			}
		}

		roles, err := iamClient.ListRoles(ctx, &iam.ListRolesInput{})
		Expect(err).To(BeNil())

		for _, role := range roles.Roles {
			if strings.Contains(*role.RoleName, awsResourceNamePrefix) {
				tags, err := iamClient.ListRoleTags(ctx, &iam.ListRoleTagsInput{
					RoleName: role.RoleName,
				})
				Expect(err).To(BeNil())

				for _, tag := range tags.Tags {
					if *tag.Key == anaws.TagBase+"TestSuite" && *tag.Value == testSuite {
						// Detach managed policies from IAM Role
						policies, err := iamClient.ListAttachedRolePolicies(ctx, &iam.ListAttachedRolePoliciesInput{
							RoleName: role.RoleName,
						})
						Expect(err).To(BeNil())
						for _, policy := range policies.AttachedPolicies {
							_, err := iamClient.DetachRolePolicy(ctx, &iam.DetachRolePolicyInput{
								RoleName:  role.RoleName,
								PolicyArn: policy.PolicyArn,
							})
							Expect(err).To(BeNil())
						}

						// Delete inline policies from IAM Role
						inlinePolicies, err := iamClient.ListRolePolicies(ctx, &iam.ListRolePoliciesInput{
							RoleName: role.RoleName,
						})
						Expect(err).To(BeNil())
						for _, policyName := range inlinePolicies.PolicyNames {
							_, err := iamClient.DeleteRolePolicy(ctx, &iam.DeleteRolePolicyInput{
								RoleName:   role.RoleName,
								PolicyName: &policyName,
							})
							Expect(err).To(BeNil())
						}

						// Delete IAM Role
						_, err = iamClient.DeleteRole(ctx, &iam.DeleteRoleInput{
							RoleName: role.RoleName,
						})
						Expect(err).To(BeNil())

						break
					}
				}
			}
		}
	})
})
