package intent

import "github.com/minosfleet/minosd/internal/talosline"

// The document kinds each Talos line knows, by the first line that knows
// them. Taken from the registrations of the Talos machinery of each line
// (v1.13.12, v1.14.5 and v1.15.0); a test fails when the pinned machinery
// registers a kind that is not here. No kind of 1.13 was removed in 1.14,
// and none of 1.14 in 1.15. A kind of a line above the newest supported one
// is refused in an intent (supportedKind).
//
// A comparison decides "the machine's Talos does not know this document"
// from the machine's own version with this table, never from the agent's
// machinery: a newer machinery loads a kind an older machine refuses.
var kindsSince = map[string]string{
	"BlackholeRouteConfig":            "1.13",
	"BondConfig":                      "1.13",
	"BridgeConfig":                    "1.13",
	"DHCPv4Config":                    "1.13",
	"DHCPv6Config":                    "1.13",
	"DummyLinkConfig":                 "1.13",
	"EnvironmentConfig":               "1.13",
	"EthernetConfig":                  "1.13",
	"EventSinkConfig":                 "1.13",
	"ExistingVolumeConfig":            "1.13",
	"ExtensionServiceConfig":          "1.13",
	"ExternalVolumeConfig":            "1.13",
	"HCloudVIPConfig":                 "1.13",
	"HostnameConfig":                  "1.13",
	"ImageVerificationConfig":         "1.13",
	"KmsgLogConfig":                   "1.13",
	"KubeSpanConfig":                  "1.13",
	"KubeSpanEndpointsConfig":         "1.13",
	"Layer2VIPConfig":                 "1.13",
	"LinkAliasConfig":                 "1.13",
	"LinkConfig":                      "1.13",
	"NetworkDefaultActionConfig":      "1.13",
	"NetworkRuleConfig":               "1.13",
	"OOMConfig":                       "1.13",
	"PCIDriverRebindConfig":           "1.13",
	"RawVolumeConfig":                 "1.13",
	"RegistryAuthConfig":              "1.13",
	"RegistryMirrorConfig":            "1.13",
	"RegistryTLSConfig":               "1.13",
	"ResolverConfig":                  "1.13",
	"RoutingRuleConfig":               "1.13",
	"SideroLinkConfig":                "1.13",
	"StaticHostConfig":                "1.13",
	"SwapVolumeConfig":                "1.13",
	"TCPProbeConfig":                  "1.13",
	"TimeSyncConfig":                  "1.13",
	"TrustedRootsConfig":              "1.13",
	"UserVolumeConfig":                "1.13",
	"VLANConfig":                      "1.13",
	"VRFConfig":                       "1.13",
	"VolumeConfig":                    "1.13",
	"WatchdogTimerConfig":             "1.13",
	"WireguardConfig":                 "1.13",
	"ZswapConfig":                     "1.13",
	"v1alpha1":                        "1.13",
	"BGPInstanceConfig":               "1.14",
	"CRIBaseRuntimeSpecConfig":        "1.14",
	"CRICustomizationConfig":          "1.14",
	"ContainerConfig":                 "1.14",
	"DiscoveryIdentityConfig":         "1.14",
	"DiscoveryServiceConfig":          "1.14",
	"EtcFileConfig":                   "1.14",
	"FilesystemScrubConfig":           "1.14",
	"FilesystemTrimConfig":            "1.14",
	"HTTPProbeConfig":                 "1.14",
	"ImageCacheConfig":                "1.14",
	"KernelModuleConfig":              "1.14",
	"KubeAPIServerCAConfig":           "1.14",
	"KubeAPIServerConfig":             "1.14",
	"KubeAdmissionControlConfig":      "1.14",
	"KubeAggregatorCAConfig":          "1.14",
	"KubeAuditPolicyConfig":           "1.14",
	"KubeAuthenticationConfig":        "1.14",
	"KubeAuthorizerConfig":            "1.14",
	"KubeClusterConfig":               "1.14",
	"KubeControllerManagerConfig":     "1.14",
	"KubeCoreDNSConfig":               "1.14",
	"KubeCredentialProviderConfig":    "1.14",
	"KubeEtcdEncryptionConfig":        "1.14",
	"KubeExternalManifestConfig":      "1.14",
	"KubeFlannelCNIConfig":            "1.14",
	"KubeInlineManifestConfig":        "1.14",
	"KubeNetworkConfig":               "1.14",
	"KubeNodeConfig":                  "1.14",
	"KubePrismConfig":                 "1.14",
	"KubeProxyConfig":                 "1.14",
	"KubeSchedulerConfig":             "1.14",
	"KubeServiceAccountConfig":        "1.14",
	"KubeStaticPodConfig":             "1.14",
	"KubeTalosAPIAccessConfig":        "1.14",
	"KubeletConfig":                   "1.14",
	"LVMLogicalVolumeConfig":          "1.14",
	"LVMVolumeGroupConfig":            "1.14",
	"RAIDArrayConfig":                 "1.14",
	"SecurityProfileConfig":           "1.14",
	"SysctlConfig":                    "1.14",
	"SysfsConfig":                     "1.14",
	"UdevRulesConfig":                 "1.14",
	"UnattendedInstallConfig":         "1.14",
	"VethConfig":                      "1.14",
	"CPUPartitionConfig":              "1.15",
	"CPUScalingConfig":                "1.15",
	"ContentLibraryConfig":            "1.15",
	"DiskSMARTConfig":                 "1.15",
	"EtcdCAConfig":                    "1.15",
	"EtcdMemberConfig":                "1.15",
	"InlineDataVolumeConfig":          "1.15",
	"KubeAuthenticationWebhookConfig": "1.15",
	"MacVLANConfig":                   "1.15",
	"NetworkLinkIngressConfig":        "1.15",
	"SeccompProfileConfig":            "1.15",
	"StaticEndpointsConfig":           "1.15",
	"StoragePoolConfig":               "1.15",
	"VXLANConfig":                     "1.15",
	"VirtualMachineConfig":            "1.15",
	"VirtualMachineProfileConfig":     "1.15",
	"WorkloadResourceConfig":          "1.15",
}

// lineOpen says whether a line's documents may be written. It is the
// supported lines; a test of Talos's own redaction of a newer kind opens it.
var lineOpen = talosline.IsSupported

// supportedKind reports whether a document kind ("" for the machine
// configuration) may be written: it is a kind of a supported line, or one
// the table does not list, which the machinery's loader decides.
func supportedKind(kind string) bool {
	since, listed := kindsSince[kind]
	return kind == "" || !listed || lineOpen(since)
}
