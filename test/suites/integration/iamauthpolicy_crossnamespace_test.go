package integration

import (
	"context"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice/types"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1alpha2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	anv1alpha1 "github.com/aws/aws-application-networking-k8s/pkg/apis/applicationnetworking/v1alpha1"
	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	"github.com/aws/aws-application-networking-k8s/pkg/controllers"
	"github.com/aws/aws-application-networking-k8s/pkg/k8s"
	"github.com/aws/aws-application-networking-k8s/pkg/model/core"
	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
	"github.com/aws/aws-application-networking-k8s/pkg/utils"
	"github.com/aws/aws-application-networking-k8s/test/pkg/test"
)

// A Lattice service owned by this cluster for a route in another namespace must not be
// changed by an IAMAuthPolicy in the test namespace.
var _ = Describe("IAM Auth Policy cross-namespace isolation", Serial, Ordered, func() {
	const victimPolicy = `{"Version":"2012-10-17","Statement":[{"Effect":"Deny","Principal":"*","Action":"vpc-lattice-svcs:Invoke","Resource":"*"}]}`

	var (
		ctx         = context.Background()
		lattice     = testFramework.LatticeClient
		victimName  = "xns-victim-" + utils.RandomAlphaString(8)
		victimSvcId *string
	)

	newPolicy := func(name string, tr *gwv1alpha2.NamespacedPolicyTargetReference, annotations map[string]string) *anv1alpha1.IAMAuthPolicy {
		p := &anv1alpha1.IAMAuthPolicy{Spec: anv1alpha1.IAMAuthPolicySpec{
			Policy:    `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"vpc-lattice-svcs:Invoke","Resource":"*"}]}`,
			TargetRef: tr,
		}}
		p.Name, p.Namespace, p.Annotations = name, k8snamespace, annotations
		testFramework.ExpectCreated(ctx, p)
		return p
	}

	routeRef := func(name string) *gwv1alpha2.NamespacedPolicyTargetReference {
		return &gwv1alpha2.NamespacedPolicyTargetReference{Group: gwv1.GroupName, Kind: "HTTPRoute", Name: gwv1.ObjectName(name)}
	}

	expectReason := func(p *anv1alpha1.IAMAuthPolicy, reason gwv1.PolicyConditionReason) {
		Eventually(func(g Gomega) {
			got := &anv1alpha1.IAMAuthPolicy{}
			g.Expect(testFramework.Client.Get(ctx, client.ObjectKeyFromObject(p), got)).To(Succeed())
			g.Expect(GetPolicyStatusReason(got)).To(Equal(reason))
		}).WithTimeout(60 * time.Second).WithPolling(2 * time.Second).Should(Succeed())
	}

	expectVictimUnchanged := func() {
		Consistently(func(g Gomega) {
			svc, err := lattice.GetService(ctx, &vpclattice.GetServiceInput{ServiceIdentifier: victimSvcId})
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(svc.AuthType).To(Equal(types.AuthTypeAwsIam))
			out, err := lattice.GetAuthPolicy(ctx, &vpclattice.GetAuthPolicyInput{ResourceIdentifier: victimSvcId})
			g.Expect(err).ToNot(HaveOccurred())
			g.Expect(aws.ToString(out.Policy)).To(MatchJSON(victimPolicy))
		}).WithTimeout(30 * time.Second).WithPolling(5 * time.Second).Should(Succeed())
	}

	BeforeAll(func() {
		resp, err := lattice.CreateService(ctx, &vpclattice.CreateServiceInput{
			Name:     aws.String(victimName),
			AuthType: types.AuthTypeAwsIam,
			Tags: map[string]string{
				pkg_aws.TagManagedBy:       testFramework.DefaultTags[pkg_aws.TagManagedBy],
				model.K8SRouteNameKey:      "victim",
				model.K8SRouteNamespaceKey: k8snamespace + "-victim",
				model.K8SRouteTypeKey:      "http",
			},
		})
		Expect(err).ToNot(HaveOccurred())
		victimSvcId = resp.Id
		DeferCleanup(func() {
			_, err := lattice.DeleteService(ctx, &vpclattice.DeleteServiceInput{ServiceIdentifier: victimSvcId})
			Expect(err).ToNot(HaveOccurred())
		})
		_, err = lattice.PutAuthPolicy(ctx, &vpclattice.PutAuthPolicyInput{ResourceIdentifier: victimSvcId, Policy: aws.String(victimPolicy)})
		Expect(err).ToNot(HaveOccurred())
	})

	AfterAll(func() {
		testFramework.ExpectDeleteAllToSucceed(ctx, &anv1alpha1.IAMAuthPolicy{}, k8snamespace)
		Eventually(func(g Gomega) {
			policies := &anv1alpha1.IAMAuthPolicyList{}
			g.Expect(testFramework.Client.List(ctx, policies, client.InNamespace(k8snamespace))).To(Succeed())
			g.Expect(policies.Items).To(BeEmpty())
		}).Should(Succeed())
	})

	It("rejects a targetRef in another namespace", func() {
		tr := routeRef("victim")
		ns := gwv1.Namespace(k8snamespace + "-victim")
		tr.Namespace = &ns
		p := newPolicy("xns-targetref", tr, nil)
		expectReason(p, gwv1.PolicyReasonInvalid)
	})

	It("does not write auth through a service-name-override naming another namespace's service", func() {
		_, svc := testFramework.NewHttpApp(test.HTTPAppOptions{Name: "xns-decoy", Namespace: k8snamespace})
		route := testFramework.NewHttpRoute(testGateway, svc, "Service")
		route.Annotations = map[string]string{k8s.ServiceNameOverrideAnnotation: victimName}
		testFramework.ExpectCreated(ctx, route)
		DeferCleanup(func() { testFramework.ExpectDeletedThenNotFound(ctx, route) })

		p := newPolicy("xns-override", routeRef(route.Name), nil)
		expectReason(p, gwv1.PolicyReasonConflicted)
		expectVictimUnchanged()
	})

	It("does not remove auth through a forged resource-id annotation", func() {
		dep, svc := testFramework.NewHttpApp(test.HTTPAppOptions{Name: "xns-forged", Namespace: k8snamespace})
		route := testFramework.NewHttpRoute(testGateway, svc, "Service")
		testFramework.ExpectCreated(ctx, dep, svc, route)
		DeferCleanup(func() { testFramework.ExpectDeletedThenNotFound(ctx, route, svc, dep) })
		testFramework.GetVpcLatticeService(ctx, core.NewHTTPRoute(*route))

		forged := map[string]string{
			controllers.IAMAuthPolicyAnnotationResId: aws.ToString(victimSvcId),
			controllers.IAMAuthPolicyAnnotationType:  model.ServiceType,
		}
		// On upsert the controller cleans up the recorded resource when it differs from the target.
		p := newPolicy("xns-forged", routeRef(route.Name), forged)
		expectReason(p, gwv1.PolicyReasonAccepted)
		expectVictimUnchanged()

		// On delete the controller cleans up the recorded resource.
		Eventually(func(g Gomega) {
			g.Expect(testFramework.Client.Get(ctx, client.ObjectKeyFromObject(p), p)).To(Succeed())
			for k, v := range forged {
				p.Annotations[k] = v
			}
			g.Expect(testFramework.Client.Update(ctx, p)).To(Succeed())
		}).Should(Succeed())
		testFramework.ExpectDeletedThenNotFound(ctx, p)
		expectVictimUnchanged()
	})
})
