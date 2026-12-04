package model

import "fmt"

// FeatureFlags controls which Stubbington-Padova extensions are active in the model.
// Each flag maps to a specific extension from the research notes.
// When disabled, the model falls back to the baseline Dalla Man 2014 behavior
// for that subsystem, enabling rigorous leave-one-out ablation studies.
type FeatureFlags struct {
	// Insulin Absorption Pathway
	NiacinamideVasodilation bool // Ext 1/25/26: Fiasp niacinamide-enhanced transit chain (vasodilation + monomer boost)
	DepotPenalty            bool // Ext 2: Square-cube law for large bolus depot penalty
	TransitChain            bool // Ext 26: 5-compartment Erlang insulin absorption (vs legacy 2-compartment)
	DualPathwayAbsorption   bool // Ext 32: Fast capillary (80%) + slow lymphatic (20%) SC pathways
	ExerciseSCBloodFlow     bool // Ext 27a: Exercise-induced subcutaneous blood flow acceleration

	// Gut Absorption & Gastric Motility
	MacronutrientDelay  bool // Ext 12: Fat/protein-dependent gastric delay
	CircadianMotility   bool // Ext 14: Sleep-dependent gastric emptying reduction
	DuodenalBrake       bool // Ext 17: Caloric load-dependent pyloric sphincter control
	GlycemicGastricMod  bool // Ext 9/A4: BG-dependent gastric emptying (hyper slows, hypo accelerates)
	FastingGastricAccel bool // MMC phase III fasting gastric acceleration
	IntestinalDampening bool // Ext C1: Fat-dependent intestinal absorption (Kabs) dampening
	DynamicGlycemicIndex bool // Ext 36: Dynamic Kabs adjustment based on glycemic index

	// Insulin Action Modifiers
	FastingReceptorUpReg      bool // Ext 4: Fasting-induced receptor up-regulation (FIIS/Rup ODE)
	ConcentrationP2U          bool // Ext 24: Concentration-dependent insulin action acceleration
	CircadianInsulinSens      bool // Ext 31: Dawn phenomenon IS modifier (Vmx circadian)
	ExerciseInsulinSens       bool // Ext 27b: Exercise-induced insulin sensitivity amplification
	InsulinEnhancedVm0        bool // Ext 23: Insulin-enhanced non-insulin-mediated glucose uptake
	ExerciseContractionUptake bool // Ext 27c: AMPK/GLUT4 contraction-mediated glucose uptake
	SlowInsulinAction         bool // Ext 41: Dual-compartment insulin action (fast GLUT4 + slow glycogen synthase)

	// Hepatic / EGP Modifiers
	GlucagonResponse      bool // Ext 3: Counter-regulatory glucagon ODE + EGP floor
	FastEGPSuppression    bool // Ext 18: Direct (fast) insulin-EGP suppression (Cherrington 1999)
	DynamicEGPFloor       bool // Ext 19: Dynamic insulin-dependent EGP minimum floor
	SympatheticDrive      bool // Ext 29: Stimulant PK → EGP modifier (amphetamine)
	HepaticAutoregulation bool // Ext 34: Rate-dependent hepatic autoregulation
	PortalGlucose         bool // Ext 33: Portal vein glucose transit compartment
	HepaticGlucoseUptake  bool // Ext 40: Net hepatic glucose uptake during meals (liver absorbs glucose)

	// Glucose Kinetics Modifiers
	GlucoseToxicity bool // Ext 10: Hyperglycemia-induced insulin resistance (Uid reduction)
	FPIA            bool // Ext 7: First-phase insulin absence — hepatic glucose surge
	MITL            bool // Ext 8: Meal-induced transport limitation (K1 reduction)
	SplanchnicExtraction bool // Ext 16: Hepatic first-pass glucose extraction (used when PortalGlucose=false)
	GlucoseEffectiveness bool // Ext 39: Non-insulin-mediated glucose uptake (Bergman SG)

	// Protein & Macronutrient Processing
	ProteinGNG bool // Ext 28: Protein gluconeogenesis transit chain

	// Counter-Regulatory Pathways
	EpinephrineResponse bool // Ext 35: Epinephrine counter-regulatory pathway (peripheral IR + EGP boost)

	// Thermic & Metabolic
	TEF bool // Ext 30: Thermic effect of food (diet-induced thermogenesis)

	// Auto-Mode Insulin Delivery
	ReactiveBasal bool // Ext 5: Virtual Omnipod 5 reactive auto-basal delivery
}

// AllFeaturesEnabled returns a FeatureFlags with every extension active.
// This is the production default — no behavior change from the current model.
func AllFeaturesEnabled() FeatureFlags {
	return FeatureFlags{
		NiacinamideVasodilation:    true,
		DepotPenalty:               true,
		TransitChain:               true,
		DualPathwayAbsorption:      true,
		ExerciseSCBloodFlow:        true,
		MacronutrientDelay:         true,
		CircadianMotility:          true,
		DuodenalBrake:              true,
		GlycemicGastricMod:        true,
		FastingGastricAccel:        true,
		IntestinalDampening:        true,
		DynamicGlycemicIndex:       true,
		FastingReceptorUpReg:       true,
		ConcentrationP2U:           true,
		CircadianInsulinSens:       true,
		ExerciseInsulinSens:        true,
		InsulinEnhancedVm0:         true,
		ExerciseContractionUptake:  true,
		SlowInsulinAction:          false, // Disabled: Was a crutch to bypass MITL and counteract ReactiveBasal crashes.
		GlucagonResponse:           true,
		FastEGPSuppression:         true,
		DynamicEGPFloor:            true,
		SympatheticDrive:           true,
		HepaticAutoregulation:      true,
		PortalGlucose:              true,
		HepaticGlucoseUptake:       false, // Disabled: Double-counts first-pass hepatic extraction (fExtract)
		GlucoseToxicity:            false, // Disabled: ablation shows 0 beneficial/25 harmful. Creates positive feedback loop from prediction errors.
		FPIA:                       true,
		MITL:                       true, // Ext 8: Matches production Stubbington behavior (NewStubbingtonModel hard-codes EnableMITL: true).
		SplanchnicExtraction:       false, // Disabled: Double-counts hepatic first-pass extraction already modeled by F=0.90, forcing F->1.5x.
		GlucoseEffectiveness:       false, // Disabled: Double-counts non-insulin-mediated glucose disposal (Vm0)
		ProteinGNG:                 false, // TEMPORARILY DISABLED: ablation shows overfitting (SOLO Δ=-2.11, 25 beneficial configs). Adds uncontrolled glucose bypassing F, forcing GDE→0.30.
		EpinephrineResponse:        true,
		TEF:                        true,
		ReactiveBasal:              false, // Disabled: Hallucinates auto-basal that didn't happen historically, forcing ISM->0.25 to prevent phantom crashes.
	}
}

// BaselineDallaMan returns a FeatureFlags with all extensions disabled.
// This produces the original Dalla Man 2014 model behavior for use as a
// scientific control in ablation studies.
func BaselineDallaMan() FeatureFlags {
	return FeatureFlags{} // All false
}

// AblationConfig defines a named feature flag configuration for ablation studies.
type AblationConfig struct {
	Name                 string       `json:"name"`
	Description          string       `json:"description"`
	ExtRef               string       `json:"extRef"`               // Extension reference (e.g., "Ext 3")
	Flags                FeatureFlags `json:"flags"`
	UsePublishedBaseline bool         `json:"usePublishedBaseline"` // If true, use NewBaselineUvaPadovaModel with published params (no tuning)
	IsStubbington        bool         `json:"isStubbington"`        // If true, use Stubbington-Padova model (different ODE system)
	Depth                int          `json:"depth"`                // 0=reference, 1=single, 2=pair, 3=triple
}

// LeaveOneOutConfigs returns all ablation configurations for leave-one-out studies.
// Each config disables exactly ONE feature from the full production model.
func LeaveOneOutConfigs() []AblationConfig {
	all := AllFeaturesEnabled()

	configs := []AblationConfig{
		// Insulin Absorption Pathway
		{Name: "No Niacinamide", Description: "Disable Fiasp niacinamide vasodilation + monomer acceleration", ExtRef: "Ext 1/25/26",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.NiacinamideVasodilation = false })},
		{Name: "No Depot Penalty", Description: "Disable square-cube law depot absorption penalty", ExtRef: "Ext 2",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.DepotPenalty = false })},
		{Name: "No Transit Chain", Description: "Fall back to 2-compartment insulin absorption", ExtRef: "Ext 26",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.TransitChain = false })},
		{Name: "No Dual-Pathway", Description: "Disable lymphatic slow absorption pathway", ExtRef: "Ext 32",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.DualPathwayAbsorption = false })},

		// Gut Absorption & Gastric Motility
		{Name: "No Macronutrient Delay", Description: "Disable fat/protein gastric delay scaling", ExtRef: "Ext 12",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.MacronutrientDelay = false })},
		{Name: "No Circadian Motility", Description: "Disable sleep-dependent gastric emptying", ExtRef: "Ext 14",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.CircadianMotility = false })},
		{Name: "No Duodenal Brake", Description: "Disable caloric load-dependent pyloric control", ExtRef: "Ext 17",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.DuodenalBrake = false })},
		{Name: "No Glycemic Gastric Mod", Description: "Disable BG-dependent gastric emptying feedback", ExtRef: "Ext 9",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.GlycemicGastricMod = false })},
		{Name: "No Dynamic GI", Description: "Disable dynamic Kabs adjustment based on Glycemic Index", ExtRef: "Ext 36",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.DynamicGlycemicIndex = false })},

		// Insulin Action Modifiers
		{Name: "No Fasting Receptor UpReg", Description: "Disable fasting-induced insulin receptor up-regulation", ExtRef: "Ext 4",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.FastingReceptorUpReg = false })},
		{Name: "No Concentration P2U", Description: "Disable concentration-dependent insulin action acceleration", ExtRef: "Ext 24",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.ConcentrationP2U = false })},
		{Name: "No Circadian IS", Description: "Disable circadian insulin sensitivity modulation", ExtRef: "Ext 31",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.CircadianInsulinSens = false })},
		{Name: "No Slow Insulin Action", Description: "Disable dual-compartment insulin action (fast-only X)", ExtRef: "Ext 41",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.SlowInsulinAction = false })},

		// Hepatic / EGP Modifiers
		{Name: "No Glucagon Response", Description: "Disable counter-regulatory glucagon ODE + EGP floor", ExtRef: "Ext 3",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.GlucagonResponse = false })},
		{Name: "No Fast EGP Suppression", Description: "Disable direct fast insulin-EGP suppression", ExtRef: "Ext 18",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.FastEGPSuppression = false })},
		{Name: "No Sympathetic Drive", Description: "Disable stimulant PK → EGP modifier", ExtRef: "Ext 29",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.SympatheticDrive = false })},
		{Name: "No Hepatic Autoregulation", Description: "Disable rate-dependent hepatic autoregulation", ExtRef: "Ext 34",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.HepaticAutoregulation = false })},
		{Name: "No Portal Glucose", Description: "Fall back to static splanchnic extraction", ExtRef: "Ext 33",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.PortalGlucose = false })},

		// Glucose Kinetics
		{Name: "No Glucose Toxicity", Description: "Disable hyperglycemia-induced insulin resistance", ExtRef: "Ext 10",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.GlucoseToxicity = false })},
		{Name: "No FPIA", Description: "Disable first-phase insulin absence hepatic surge", ExtRef: "Ext 7",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.FPIA = false })},

		// Protein & Macronutrient
		{Name: "No Protein GNG", Description: "Disable protein gluconeogenesis transit chain", ExtRef: "Ext 28",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.ProteinGNG = false })},

		// Counter-Regulatory
		{Name: "No Epinephrine", Description: "Disable epinephrine counter-regulatory pathway", ExtRef: "Ext 35",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.EpinephrineResponse = false })},

		// Thermic & Metabolic
		{Name: "No TEF", Description: "Disable thermic effect of food", ExtRef: "Ext 30",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.TEF = false })},

		// Auto-Mode Delivery
		{Name: "No Reactive Basal", Description: "Disable virtual Omnipod 5 reactive auto-basal", ExtRef: "Ext 5",
			Flags: withDisabled(all, func(f *FeatureFlags) { f.ReactiveBasal = false })},
	}

	// Set depth=1 for all leave-one-out configs
	for i := range configs {
		configs[i].Depth = 1
	}

	return configs
}

// withDisabled returns a copy of the given flags with one modification applied.
func withDisabled(base FeatureFlags, modify func(*FeatureFlags)) FeatureFlags {
	copy := base
	modify(&copy)
	return copy
}

// featureDescriptor maps a short name to a flag disabler function.
type featureDescriptor struct {
	ShortName string
	ExtRef    string
	Disable   func(*FeatureFlags)
}

// featureDescriptors returns all toggle-able feature descriptors for combinatorial generation.
func featureDescriptors() []featureDescriptor {
	return []featureDescriptor{
		{"Niacinamide", "Ext 1/25/26", func(f *FeatureFlags) { f.NiacinamideVasodilation = false }},
		{"Depot Penalty", "Ext 2", func(f *FeatureFlags) { f.DepotPenalty = false }},
		{"Transit Chain", "Ext 26", func(f *FeatureFlags) { f.TransitChain = false }},
		{"Dual-Pathway", "Ext 32", func(f *FeatureFlags) { f.DualPathwayAbsorption = false }},
		{"Macronutrient Delay", "Ext 12", func(f *FeatureFlags) { f.MacronutrientDelay = false }},
		{"Circadian Motility", "Ext 14", func(f *FeatureFlags) { f.CircadianMotility = false }},
		{"Duodenal Brake", "Ext 17", func(f *FeatureFlags) { f.DuodenalBrake = false }},
		{"Glycemic Gastric Mod", "Ext 9", func(f *FeatureFlags) { f.GlycemicGastricMod = false }},
		{"Dynamic GI", "Ext 36", func(f *FeatureFlags) { f.DynamicGlycemicIndex = false }},
		{"Fasting Receptor UpReg", "Ext 4", func(f *FeatureFlags) { f.FastingReceptorUpReg = false }},
		{"Concentration P2U", "Ext 24", func(f *FeatureFlags) { f.ConcentrationP2U = false }},
		{"Circadian IS", "Ext 31", func(f *FeatureFlags) { f.CircadianInsulinSens = false }},
		{"Slow Insulin Action", "Ext 41", func(f *FeatureFlags) { f.SlowInsulinAction = false }},
		{"Glucagon Response", "Ext 3", func(f *FeatureFlags) { f.GlucagonResponse = false }},
		{"Fast EGP Suppression", "Ext 18", func(f *FeatureFlags) { f.FastEGPSuppression = false }},
		{"Sympathetic Drive", "Ext 29", func(f *FeatureFlags) { f.SympatheticDrive = false }},
		{"Hepatic Autoregulation", "Ext 34", func(f *FeatureFlags) { f.HepaticAutoregulation = false }},
		{"Portal Glucose", "Ext 33", func(f *FeatureFlags) { f.PortalGlucose = false }},
		{"Hepatic Glucose Uptake", "Ext 40", func(f *FeatureFlags) { f.HepaticGlucoseUptake = false }},
		{"Glucose Toxicity", "Ext 10", func(f *FeatureFlags) { f.GlucoseToxicity = false }},
		{"FPIA", "Ext 7", func(f *FeatureFlags) { f.FPIA = false }},
		{"Glucose Effectiveness", "Ext 39", func(f *FeatureFlags) { f.GlucoseEffectiveness = false }},
		{"Protein GNG", "Ext 28", func(f *FeatureFlags) { f.ProteinGNG = false }},
		{"Epinephrine", "Ext 35", func(f *FeatureFlags) { f.EpinephrineResponse = false }},
		{"TEF", "Ext 30", func(f *FeatureFlags) { f.TEF = false }},
		{"Reactive Basal", "Ext 5", func(f *FeatureFlags) { f.ReactiveBasal = false }},
	}
}

// CombinationConfigs generates all C(n, depth) ablation configs that disable
// exactly `depth` features simultaneously. depth=2 for pairwise, depth=3 for triple.
func CombinationConfigs(depth int) []AblationConfig {
	descs := featureDescriptors()
	n := len(descs)
	var configs []AblationConfig

	// Generate all combinations of `depth` indices from [0, n)
	indices := make([]int, depth)
	for i := range indices {
		indices[i] = i
	}

	for {
		// Build config for current combination
		all := AllFeaturesEnabled()
		var names, refs []string
		for _, idx := range indices {
			descs[idx].Disable(&all)
			names = append(names, descs[idx].ShortName)
			refs = append(refs, descs[idx].ExtRef)
		}

		name := "No "
		for i, n := range names {
			if i > 0 {
				name += " + "
			}
			name += n
		}

		refStr := ""
		for i, r := range refs {
			if i > 0 {
				refStr += ", "
			}
			refStr += r
		}

		configs = append(configs, AblationConfig{
			Name:        name,
			Description: fmt.Sprintf("Disable %d features: %s", depth, name),
			ExtRef:      refStr,
			Flags:       all,
			Depth:       depth,
		})

		// Advance to next combination (lexicographic order)
		i := depth - 1
		for i >= 0 && indices[i] == n-depth+i {
			i--
		}
		if i < 0 {
			break
		}
		indices[i]++
		for j := i + 1; j < depth; j++ {
			indices[j] = indices[j-1] + 1
		}
	}

	return configs
}
