package cmd

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/takara9/marmot/api"
)

var _ = Describe("get all", func() {
	AfterEach(func() {
		getAllMode = false
		getAllPrinted = false
		labelSelector = ""
		outputStyle = "text"
		watchMode = false
	})

	It("parses all as a resource name", func() {
		names, err := parseGetResourceNames("all")
		Expect(err).NotTo(HaveOccurred())
		Expect(names).To(Equal([]string{"all"}))
	})

	It("rejects NAME, non-text output and watch", func() {
		outputStyle = "text"
		Expect(getAllResources([]string{"web"})).To(HaveOccurred())

		outputStyle = "json"
		Expect(getAllResources(nil)).To(HaveOccurred())

		outputStyle = "text"
		watchMode = true
		Expect(getAllResources(nil)).To(HaveOccurred())
	})

	It("skips empty sections only in all mode", func() {
		Expect(skipEmptyAllSection(0)).To(BeFalse())

		getAllMode = true
		Expect(skipEmptyAllSection(0)).To(BeTrue())
		Expect(getAllPrinted).To(BeFalse())
		Expect(skipEmptyAllSection(2)).To(BeFalse())
		Expect(getAllPrinted).To(BeTrue())
	})

	It("filters generic resources by label selector", func() {
		matched := map[string]interface{}{"env": "prod"}
		other := map[string]interface{}{"env": "dev"}
		items := []api.NetworkLoadBalancer{
			{Metadata: api.Metadata{Name: "a", Labels: &matched}},
			{Metadata: api.Metadata{Name: "b", Labels: &other}},
		}

		labelSelector = "env=prod"
		result := filterByLabel(items, func(i api.NetworkLoadBalancer) *map[string]interface{} { return i.Metadata.Labels })
		Expect(result).To(HaveLen(1))
		Expect(result[0].Metadata.Name).To(Equal("a"))
	})
})
