import React, { useEffect, useRef, useState } from 'react';
import {
  Barcode,
  Camera,
  CheckCircle2,
  Cpu,
  Crop,
  Database,
  Edit3,
  FileImage,
  RefreshCw,
  Search,
  Sparkles,
  Trash2,
  Upload,
  X,
  ZoomIn,
  AlertTriangle,
} from 'lucide-react';
import {
  createFood,
  errorMessage,
  fetchScannerHealth,
  isAbortError,
  isBarcodeLookupError,
  lookupBarcode,
  scanIngredientsLabel,
  scanNutritionLabel,
  searchUSDAFoods,
  updateFood,
} from '../../api';
import type {
  FoodItem,
  FoodPhysicalForm,
  NovaSource,
  NutriScoreSource,
  FoodUpsertPayload,
  ScannedFoodPreview,
  ScannerHealthResponse,
  OFFSanityIssue,
  USDASearchDataType,
  USDASearchResult,
} from '../../types';
import { createLiveBarcodeScanner, isNativeBarcodeDetectorSupported } from './barcodeDecoder';
import {
  formatFoodMatrixSource,
  hasFoodMatrix,
  needsIngredientsScan,
} from './foodDetailPresentation';
import {
  COMMON_FOOD_CATEGORIES,
  EST_SOURCE_TOOLTIP,
  EST_SOURCE_TOOLTIP_NOVA,
  GI_TIERS,
  PHYSICAL_FORMS,
  formatSourceLabel,
  getGITierMeta,
  getNovaMeta,
  getNutriscoreMeta,
  isNovaComputed,
  isNutriScoreComputed,
  giTierToIndex,
} from './giTiers';
import { describeSanityIssue } from './offSanity';
import { inferCaffeineMg } from '../../utils/caffeine';
import PerspectiveCropper from './PerspectiveCropper';
import type { WarpedImageResult } from './perspectiveWarp';
import FoodServingFields from './FoodServingFields';
import {
  applyAutoMultipliers,
  buildServingCountPayload,
  buildServingUnitPayload,
  portionDraftsFromFood,
  serializePortionDrafts,
  validatePortionDrafts,
  validateServingCountDraft,
  type PortionDraft,
} from './foodServingForm';
import { formatQuantityNumber } from '../../utils/mealQuantity';

export type ScannerTab = 'barcode' | 'usda' | 'photo' | 'manual';

interface ScanAddFoodModalProps {
  editingFood: FoodItem | null;
  initialTab?: ScannerTab;
  initialUsdaQuery?: string;
  onClose: () => void;
  onSaved: (saved: FoodItem) => Promise<void> | void;
  onSelectExisting?: (existing: FoodItem) => void;
  showNotification: (msg: string, type: 'success' | 'error') => void;
}

interface FormState {
  name: string;
  brand: string;
  category: string;
  barcode: string;
  serving_desc: string;
  serving_weight_g: string;
  carbs_g: number;
  sugar_g: number;
  fat_g: number;
  saturated_fat_g: string;
  protein_g: number;
  fiber_g: number;
  gi_tier: string;
  glycemic_index: number;
  gi_rationale: string;
  ingredients_text: string;
  source: string;
  gi_clamped: boolean;
  nova_group: string;
  nutriscore_grade: string;
  additives_count: string;
  physical_form: FoodPhysicalForm;
  sodium_mg: string;
  caffeine_mg: number;
  caffeine_touched: boolean;
  alcohol_grams: number;
  /** Provenance captured at load time; used to detect user edits below. */
  nutriscore_source: string;
  nova_source: string;
  /** True once the user manually edits the NOVA group in this session. */
  nova_touched: boolean;
  /** True once the user manually edits the Nutri-Score grade in this session. */
  nutriscore_touched: boolean;
  /** Optional serving metadata (count/unit per base serving) with dirty tracking. */
  serving_count: string;
  serving_unit: string;
  serving_count_touched: boolean;
  serving_unit_touched: boolean;
  solid_lag_min: number | null;
  matrix_coupling: number | null;
  viscosity: number | null;
  matrix_source: string;
  matrix_rationale: string;
}

function emptyFormState(): FormState {
  return {
    name: '',
    brand: '',
    category: 'Uncategorized',
    barcode: '',
    serving_desc: '',
    serving_weight_g: '',
    carbs_g: 0,
    sugar_g: 0,
    fat_g: 0,
    saturated_fat_g: '',
    protein_g: 0,
    fiber_g: 0,
    gi_tier: '',
    glycemic_index: 0,
    gi_rationale: '',
    ingredients_text: '',
    source: 'manual',
    gi_clamped: false,
    nova_group: '',
    nutriscore_grade: '',
    additives_count: '',
    // Defaults: solid form, no sodium, no provenance, nothing user-touched yet.
    physical_form: 'solid',
    sodium_mg: '',
    caffeine_mg: 0,
    caffeine_touched: false,
    alcohol_grams: 0,
    nutriscore_source: '',
    nova_source: '',
    nova_touched: false,
    nutriscore_touched: false,
    serving_count: '',
    serving_unit: '',
    serving_count_touched: false,
    serving_unit_touched: false,
    solid_lag_min: null,
    matrix_coupling: null,
    viscosity: null,
    matrix_source: '',
    matrix_rationale: '',
  };
}

function formStateFromFood(food: FoodItem): FormState {
  return {
    name: food.name || '',
    brand: food.brand || '',
    category: food.category || 'Uncategorized',
    barcode: food.barcode || '',
    serving_desc: food.serving_desc || '',
    serving_weight_g:
      food.serving_weight_g && food.serving_weight_g > 0 ? String(food.serving_weight_g) : '',
    carbs_g: food.carbs_g || 0,
    sugar_g: food.sugar_g || 0,
    fat_g: food.fat_g || 0,
    saturated_fat_g:
      food.saturated_fat_g !== undefined && food.saturated_fat_g !== null
        ? String(food.saturated_fat_g)
        : '',
    protein_g: food.protein_g || 0,
    fiber_g: food.fiber_g || 0,
    gi_tier: food.gi_tier || '',
    glycemic_index: food.glycemic_index || 0,
    gi_rationale: food.gi_rationale || '',
    ingredients_text: food.ingredients_text || '',
    source: food.source || 'manual',
    gi_clamped: Boolean(food.gi_clamped),
    nova_group:
      food.nova_group !== undefined && food.nova_group !== null ? String(food.nova_group) : '',
    nutriscore_grade: food.nutriscore_grade || '',
    additives_count:
      food.additives_count !== undefined && food.additives_count !== null
        ? String(food.additives_count)
        : '',
    physical_form: food.physical_form || 'solid',
    sodium_mg:
      food.sodium_mg !== undefined && food.sodium_mg !== null ? String(food.sodium_mg) : '',
    caffeine_mg: food.caffeine_mg ?? 0,
    caffeine_touched: true,
    alcohol_grams: food.alcohol_grams ?? 0,
    nutriscore_source: food.nutriscore_source || '',
    nova_source: food.nova_source || '',
    nova_touched: false,
    nutriscore_touched: false,
    serving_count:
      food.serving_count != null && food.serving_count > 0
        ? formatQuantityNumber(food.serving_count)
        : '',
    serving_unit: food.serving_unit || '',
    serving_count_touched: false,
    serving_unit_touched: false,
    solid_lag_min: food.solid_lag_min ?? null,
    matrix_coupling: food.matrix_coupling ?? null,
    viscosity: food.viscosity ?? null,
    matrix_source: food.matrix_source || '',
    matrix_rationale: food.matrix_rationale || '',
  };
}

function formStateFromPreview(p: ScannedFoodPreview): FormState {
  return {
    name: p.name || '',
    brand: p.brand || '',
    category: p.category || 'Uncategorized',
    barcode: p.barcode || '',
    serving_desc: p.serving_desc || p.serving_description || '',
    serving_weight_g:
      p.serving_weight_g && p.serving_weight_g > 0 ? String(p.serving_weight_g) : '',
    carbs_g: p.carbs_g || 0,
    sugar_g: p.sugar_g || 0,
    fat_g: p.fat_g || 0,
    saturated_fat_g:
      p.saturated_fat_g !== undefined && p.saturated_fat_g !== null
        ? String(p.saturated_fat_g)
        : '',
    protein_g: p.protein_g || 0,
    fiber_g: p.fiber_g || 0,
    gi_tier: p.gi_tier || '',
    glycemic_index: p.glycemic_index || 0,
    gi_rationale: p.gi_rationale || '',
    ingredients_text: p.ingredients_text || '',
    source: p.source || 'manual',
    gi_clamped: Boolean(p.gi_clamped),
    nova_group:
      p.nova_group !== undefined && p.nova_group !== null ? String(p.nova_group) : '',
    nutriscore_grade: p.nutriscore_grade || '',
    additives_count:
      p.additives_count !== undefined && p.additives_count !== null
        ? String(p.additives_count)
        : '',
    physical_form: p.physical_form || 'solid',
    sodium_mg: p.sodium_mg !== undefined && p.sodium_mg !== null ? String(p.sodium_mg) : '',
    caffeine_mg: p.caffeine_mg ?? inferCaffeineMg(p.name || ''),
    caffeine_touched: false,
    alcohol_grams: p.alcohol_grams ?? 0,
    nutriscore_source: p.nutriscore_source || '',
    nova_source: p.nova_source || '',
    nova_touched: false,
    nutriscore_touched: false,
    // Scanner previews carry no serving metadata; fresh scans start empty and
    // backend read-time inference appears after save. Existing-match editing
    // loads the full saved food separately.
    serving_count: '',
    serving_unit: '',
    serving_count_touched: false,
    serving_unit_touched: false,
    solid_lag_min: p.solid_lag_min ?? null,
    matrix_coupling: p.matrix_coupling ?? null,
    viscosity: p.viscosity ?? null,
    matrix_source: p.matrix_source || '',
    matrix_rationale: p.matrix_rationale || '',
  };
}

const ScanAddFoodModal: React.FC<ScanAddFoodModalProps> = ({
  editingFood,
  initialTab,
  initialUsdaQuery,
  onClose,
  onSaved,
  onSelectExisting,
  showNotification,
}) => {
  const isEditing = editingFood !== null;
  const [activeTab, setActiveTab] = useState<ScannerTab>(
    isEditing ? 'manual' : (initialTab ?? 'barcode')
  );
  const [form, setForm] = useState<FormState>(() =>
    editingFood ? formStateFromFood(editingFood) : emptyFormState()
  );
  const [inReviewMode, setInReviewMode] = useState<boolean>(isEditing);
  const [scanConfidence, setScanConfidence] = useState<number | null>(null);
  const [saving, setSaving] = useState(false);
  const [formError, setFormError] = useState<string | null>(null);
  // Named-portion drafts for the shared serving editor. Saved portions load as
  // manual-mode deep copies; an untouched collection is omitted from PUTs so
  // unrelated edits never replace it.
  const [portionDrafts, setPortionDrafts] = useState<PortionDraft[]>(() =>
    editingFood ? portionDraftsFromFood(editingFood) : []
  );
  const [portionsTouched, setPortionsTouched] = useState(false);
  const [portionsError, setPortionsError] = useState<string | null>(null);

  const resetPortionDrafts = () => {
    setPortionDrafts([]);
    setPortionsTouched(false);
    setPortionsError(null);
  };

  // Barcode state
  const [barcodeInput, setBarcodeInput] = useState('');
  const [barcodeLoading, setBarcodeLoading] = useState(false);
  const [barcodeError, setBarcodeError] = useState<string | null>(null);
  const [existingMatch, setExistingMatch] = useState<FoodItem | null>(null);
  // OFF sanity gate: findings from the last barcode lookup/preview and
  // whether the backend recommends VLM label verification. Clean OFF hits
  // keep these empty/false; VLM extraction is never auto-triggered.
  const [sanityIssues, setSanityIssues] = useState<OFFSanityIssue[]>([]);
  const [vlmFallbackRequired, setVlmFallbackRequired] = useState(false);
  const [cameraActive, setCameraActive] = useState(false);
  const [cameraError, setCameraError] = useState<string | null>(null);
  const videoRef = useRef<HTMLVideoElement | null>(null);
  const streamRef = useRef<MediaStream | null>(null);
  const stopScannerRef = useRef<(() => void) | null>(null);

  // VLM Photo state
  const [vlmHealth, setVlmHealth] = useState<ScannerHealthResponse | null>(null);
  const [healthLoading, setHealthLoading] = useState(false);

  // USDA FoodData Central search state
  const [usdaQuery, setUsdaQuery] = useState(() => initialUsdaQuery ?? '');
  const [usdaDataType, setUsdaDataType] = useState<USDASearchDataType>('all');
  const [usdaLoading, setUsdaLoading] = useState(false);
  const [usdaError, setUsdaError] = useState<string | null>(null);
  const [usdaResults, setUsdaResults] = useState<USDASearchResult[]>([]);
  const [usdaTotalHits, setUsdaTotalHits] = useState<number | null>(null);
  const [usdaUsingDemoKey, setUsdaUsingDemoKey] = useState(false);
  const [usdaSearchedOnce, setUsdaSearchedOnce] = useState(false);
  const usdaSearchAbortRef = useRef<AbortController | null>(null);
  const [labelImage, setLabelImage] = useState<WarpedImageResult | null>(null);
  const [ingredientsImage, setIngredientsImage] = useState<WarpedImageResult | null>(null);
  const [photoBarcode, setPhotoBarcode] = useState('');
  const [vlmScanning, setVlmScanning] = useState(false);
  const [vlmError, setVlmError] = useState<string | null>(null);
  const [ingredientsScanning, setIngredientsScanning] = useState(false);
  const [ingredientsScanError, setIngredientsScanError] = useState<string | null>(null);
  const ingredientsScanInputRef = useRef<HTMLInputElement | null>(null);

  // Perspective cropper state
  const [cropTarget, setCropTarget] = useState<{
    slot: 'label' | 'ingredients';
    url: string;
  } | null>(null);
  const [lightboxImage, setLightboxImage] = useState<{ url: string; title: string } | null>(null);

  const labelRawUrlRef = useRef<string | null>(null);
  const ingRawUrlRef = useRef<string | null>(null);
  const mountedRef = useRef(true);
  const cameraStartTimerRef = useRef<number | null>(null);
  const cameraSessionIdRef = useRef(0);

  const stopCamera = () => {
    cameraSessionIdRef.current++;
    if (cameraStartTimerRef.current !== null) {
      window.clearTimeout(cameraStartTimerRef.current);
      cameraStartTimerRef.current = null;
    }
    if (stopScannerRef.current) {
      stopScannerRef.current();
      stopScannerRef.current = null;
    }
    if (streamRef.current) {
      streamRef.current.getTracks().forEach((t) => t.stop());
      streamRef.current = null;
    }
    if (videoRef.current) {
      videoRef.current.pause();
      videoRef.current.srcObject = null;
    }
    if (mountedRef.current) {
      setCameraActive(false);
    }
  };

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      stopCamera();
      usdaSearchAbortRef.current?.abort();
      if (labelRawUrlRef.current) {
        URL.revokeObjectURL(labelRawUrlRef.current);
        labelRawUrlRef.current = null;
      }
      if (ingRawUrlRef.current) {
        URL.revokeObjectURL(ingRawUrlRef.current);
        ingRawUrlRef.current = null;
      }
    };
  }, []);

  useEffect(() => {
    if (activeTab !== 'barcode') {
      stopCamera();
    }
  }, [activeTab]);

  useEffect(() => {
    if (!lightboxImage) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        setLightboxImage(null);
      }
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, [lightboxImage]);

  useEffect(() => {
    if (!isEditing && (activeTab === 'photo' || activeTab === 'usda')) {
      let cancelled = false;
      const run = async () => {
        setHealthLoading(true);
        try {
          const res = await fetchScannerHealth();
          if (!cancelled) setVlmHealth(res);
        } catch {
          if (!cancelled) setVlmHealth(null);
        } finally {
          if (!cancelled) setHealthLoading(false);
        }
      };
      void run();
      return () => {
        cancelled = true;
      };
    }
  }, [activeTab, isEditing]);

  useEffect(() => {
    const trimmed = initialUsdaQuery?.trim();
    if (isEditing || initialTab !== 'usda' || !trimmed) {
      return;
    }
    const controller = new AbortController();
    usdaSearchAbortRef.current?.abort();
    usdaSearchAbortRef.current = controller;
    const run = async () => {
      setUsdaLoading(true);
      setUsdaError(null);
      try {
        const res = await searchUSDAFoods(trimmed, 'all', 15, controller.signal);
        if (controller.signal.aborted) return;
        setUsdaResults(res.results ?? []);
        setUsdaTotalHits(res.total_hits ?? 0);
        setUsdaUsingDemoKey(Boolean(res.using_demo_key));
        setUsdaSearchedOnce(true);
      } catch (err: unknown) {
        if (isAbortError(err) || controller.signal.aborted) return;
        setUsdaError(errorMessage(err, 'USDA FDC search failed.'));
      } finally {
        if (!controller.signal.aborted && usdaSearchAbortRef.current === controller) {
          setUsdaLoading(false);
        }
      }
    };
    void run();
    return () => controller.abort();
  }, [initialTab, initialUsdaQuery, isEditing]);

  const handleSearchUSDA = async (rawQuery?: string, nextDataType?: USDASearchDataType) => {
    const q = (rawQuery ?? usdaQuery).trim();
    const dt = nextDataType ?? usdaDataType;
    if (!q) {
      setUsdaError('Enter a food name or brand to search USDA FoodData Central.');
      return;
    }
    usdaSearchAbortRef.current?.abort();
    const controller = new AbortController();
    usdaSearchAbortRef.current = controller;
    setUsdaQuery(q);
    setUsdaLoading(true);
    setUsdaError(null);
    try {
      const res = await searchUSDAFoods(q, dt, 15, controller.signal);
      if (!mountedRef.current || controller.signal.aborted) return;
      setUsdaResults(res.results ?? []);
      setUsdaTotalHits(res.total_hits ?? 0);
      setUsdaUsingDemoKey(Boolean(res.using_demo_key));
      setUsdaSearchedOnce(true);
    } catch (err: unknown) {
      if (isAbortError(err) || !mountedRef.current) return;
      setUsdaError(errorMessage(err, 'USDA FDC search failed.'));
    } finally {
      if (mountedRef.current && usdaSearchAbortRef.current === controller) {
        setUsdaLoading(false);
      }
    }
  };

  const handleSelectUSDAResult = (item: USDASearchResult) => {
    const preview = item.preview;
    setForm(formStateFromPreview(preview));
    resetPortionDrafts();
    setScanConfidence(preview.confidence ?? null);
    setSanityIssues(preview.sanity_issues ?? []);
    setVlmFallbackRequired(Boolean(preview.vlm_fallback_required));
    setExistingMatch(null);
    setInReviewMode(true);
  };

  const handleLookupBarcode = async (rawCode?: string) => {
    const code = (rawCode ?? barcodeInput).replace(/[\s-]+/g, '').trim();
    if (!code) {
      setBarcodeError('Enter or scan a UPC / EAN barcode.');
      return;
    }
    setBarcodeInput(code);
    setBarcodeLoading(true);
    setBarcodeError(null);
    setExistingMatch(null);
    // Fresh lookup: clear the previous OFF sanity verdict before fetching.
    setSanityIssues([]);
    setVlmFallbackRequired(false);
    try {
      const preview = await lookupBarcode(code);
      setSanityIssues(preview.sanity_issues ?? []);
      setVlmFallbackRequired(preview.vlm_fallback_required ?? false);
      if (preview.existing_food) {
        setExistingMatch(preview.existing_food);
        return;
      }
      setForm(formStateFromPreview(preview));
      resetPortionDrafts();
      setScanConfidence(preview.confidence ?? null);
      setInReviewMode(true);
    } catch (err: unknown) {
      if (isBarcodeLookupError(err) && err.vlmFallbackRequired) {
        // Missing/suspect OFF data (e.g. 404 barcode_not_found): surface the
        // sanity banner and point the user at the Photo tab. VLM extraction
        // is never auto-triggered — the user stays in control.
        setSanityIssues(err.sanityIssues);
        setVlmFallbackRequired(true);
        // Pre-associate the follow-up label scan with the failed barcode.
        setPhotoBarcode(code);
        return;
      }
      setBarcodeError(errorMessage(err, 'Barcode lookup failed.'));
    } finally {
      setBarcodeLoading(false);
    }
  };

  const handleToggleCamera = async () => {
    if (cameraActive) {
      stopCamera();
      return;
    }
    setCameraError(null);
    setBarcodeError(null);
    if (!navigator.mediaDevices?.getUserMedia) {
      setCameraError('Camera access is unavailable in this browser context. Enter the UPC manually below.');
      return;
    }
    const sessionId = ++cameraSessionIdRef.current;
    try {
      const stream = await navigator.mediaDevices.getUserMedia({
        video: { facingMode: { ideal: 'environment' } },
        audio: false,
      });
      if (!mountedRef.current || sessionId !== cameraSessionIdRef.current) {
        stream.getTracks().forEach((t) => t.stop());
        return;
      }
      streamRef.current = stream;
      setCameraActive(true);
      // Wait a tick for videoRef to mount.
      if (cameraStartTimerRef.current !== null) {
        window.clearTimeout(cameraStartTimerRef.current);
      }
      cameraStartTimerRef.current = window.setTimeout(() => {
        cameraStartTimerRef.current = null;
        if (!mountedRef.current || sessionId !== cameraSessionIdRef.current) return;
        const videoEl = videoRef.current;
        if (!videoEl || !streamRef.current) return;
        if (stopScannerRef.current) {
          stopScannerRef.current();
          stopScannerRef.current = null;
        }
        videoEl.srcObject = streamRef.current;
        videoEl.play().catch(() => {});
        stopScannerRef.current = createLiveBarcodeScanner(videoEl, (detectedCode) => {
          stopCamera();
          setBarcodeInput(detectedCode);
          handleLookupBarcode(detectedCode);
        });
      }, 60);
    } catch (err: unknown) {
      if (!mountedRef.current || sessionId !== cameraSessionIdRef.current) return;
      setCameraError(errorMessage(err, 'Camera permission denied. Enter the barcode manually below.'));
      stopCamera();
    }
  };

  const handleFileChosen = (slot: 'label' | 'ingredients', file: File | undefined) => {
    if (!file) return;
    const objUrl = URL.createObjectURL(file);
    if (slot === 'label') {
      if (labelRawUrlRef.current) URL.revokeObjectURL(labelRawUrlRef.current);
      labelRawUrlRef.current = objUrl;
    } else {
      if (ingRawUrlRef.current) URL.revokeObjectURL(ingRawUrlRef.current);
      ingRawUrlRef.current = objUrl;
    }
    setCropTarget({ slot, url: objUrl });
  };

  const handleRunVLMScan = async () => {
    if (!labelImage) {
      setVlmError('Please capture or upload a Nutrition Facts label photo first.');
      return;
    }
    setVlmScanning(true);
    setVlmError(null);
    try {
      const preview = await scanNutritionLabel({
        labelBlob: labelImage.blob,
        ingredientsBlob: ingredientsImage?.blob ?? null,
        barcode: photoBarcode,
      });
      setForm(formStateFromPreview(preview));
      resetPortionDrafts();
      setScanConfidence(preview.confidence ?? null);
      // The label scan itself is the verification: adopt its sanity verdict
      // and clear any fallback prompt left by a previous barcode lookup.
      setSanityIssues(preview.sanity_issues ?? []);
      setVlmFallbackRequired(false);
      if (preview.existing_food) {
        setExistingMatch(preview.existing_food);
      }
      setInReviewMode(true);
    } catch (err: unknown) {
      setVlmError(errorMessage(err, 'Label extraction failed.'));
    } finally {
      setVlmScanning(false);
    }
  };

  const handleSubmitForm = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!form.name.trim()) {
      setFormError('Food name is required.');
      return;
    }
    // Validate new serving metadata before saving; drafts keep their text.
    const countError = validateServingCountDraft(form.serving_count, form.serving_count_touched);
    const portionError = validatePortionDrafts(portionDrafts);
    const firstError = countError ?? portionError;
    if (firstError) {
      setPortionsError(portionError);
      setFormError(firstError);
      return;
    }
    setSaving(true);
    setFormError(null);

    const parsedWeight = parseFloat(form.serving_weight_g);
    const satFatTrim = form.saturated_fat_g.trim();
    const parsedSatFat = satFatTrim !== '' ? parseFloat(satFatTrim) : NaN;
    const novaTrim = form.nova_group.trim();
    const parsedNova = novaTrim !== '' ? parseInt(novaTrim, 10) : NaN;
    const addTrim = form.additives_count.trim();
    const parsedAdditives = addTrim !== '' ? parseInt(addTrim, 10) : NaN;
    const sodiumTrim = form.sodium_mg.trim();
    const parsedSodium = sodiumTrim !== '' ? parseFloat(sodiumTrim) : NaN;

    // Manual edits always win: once the user touches Nutri-Score / NOVA in this
    // form we stamp the provenance as 'manual' so the backend (and backfill)
    // never overwrites their choice with a computed or OFF value.
    const nutriscoreSource: NutriScoreSource =
      form.nutriscore_touched ? 'manual' : (form.nutriscore_source as NutriScoreSource) || undefined;
    const novaSource: NovaSource =
      form.nova_touched ? 'manual' : (form.nova_source as NovaSource) || undefined;

    const payload: FoodUpsertPayload = {
      name: form.name.trim(),
      brand: form.brand.trim() || undefined,
      category: form.category.trim() || 'Uncategorized',
      barcode: form.barcode.trim() || undefined,
      serving_desc: form.serving_desc.trim() || '1 serving',
      serving_weight_g: Number.isFinite(parsedWeight) && parsedWeight > 0 ? parsedWeight : null,
      carbs_g: Number(form.carbs_g) || 0,
      sugar_g: Number(form.sugar_g) || 0,
      fat_g: Number(form.fat_g) || 0,
      saturated_fat_g: Number.isFinite(parsedSatFat) && parsedSatFat >= 0 ? parsedSatFat : -1,
      protein_g: Number(form.protein_g) || 0,
      fiber_g: Number(form.fiber_g) || 0,
      gi_tier: form.gi_tier,
      glycemic_index: form.gi_tier ? giTierToIndex(form.gi_tier) : form.glycemic_index || 0,
      gi_rationale: form.gi_rationale.trim() || undefined,
      ingredients_text: form.ingredients_text.trim() || undefined,
      source: form.source || 'manual',
      gi_clamped: form.gi_clamped,
      nova_group: Number.isFinite(parsedNova) && parsedNova >= 1 && parsedNova <= 4 ? parsedNova : 0,
      nutriscore_grade: form.nutriscore_grade.trim().toLowerCase(),
      additives_count: Number.isFinite(parsedAdditives) && parsedAdditives >= 0 ? parsedAdditives : -1,
      physical_form: form.physical_form || 'solid',
      sodium_mg: Number.isFinite(parsedSodium) && parsedSodium >= 0 ? parsedSodium : null,
      caffeine_mg: Math.max(0, Number(form.caffeine_mg) || 0),
      alcohol_grams: Math.max(0, Number(form.alcohol_grams) || 0),
      nutriscore_source: nutriscoreSource,
      nova_source: novaSource,
      ...(hasFoodMatrix(form)
        ? {
            solid_lag_min: form.solid_lag_min,
            matrix_coupling: form.matrix_coupling,
            viscosity: form.viscosity,
            matrix_source: form.matrix_source || undefined,
            matrix_rationale: form.matrix_rationale || undefined,
          }
        : {}),
      // Meal Builder upgrade: untouched metadata is omitted (preserve on PUT);
      // cleared fields send null; portions go as a replacement document only
      // when the collection actually changed (or on create with rows).
      ...buildServingCountPayload(form.serving_count, form.serving_count_touched),
      ...buildServingUnitPayload(form.serving_unit, form.serving_unit_touched),
      ...(isEditing
        ? portionsTouched
          ? { portions: serializePortionDrafts(portionDrafts) }
          : {}
        : portionDrafts.length > 0
          ? { portions: serializePortionDrafts(portionDrafts) }
          : {}),
    };

    try {
      const saved = isEditing && editingFood
        ? await updateFood(editingFood.id, payload)
        : await createFood(payload);
      showNotification(
        isEditing ? `Updated "${saved.name}"` : `Saved "${saved.name}" to Food Library`,
        'success'
      );
      await onSaved(saved);
      onClose();
    } catch (err: unknown) {
      setFormError(errorMessage(err, 'Failed to save food.'));
    } finally {
      setSaving(false);
    }
  };

  const selectedTierMeta = getGITierMeta(form.gi_tier);
  const srcMeta = formatSourceLabel(form.source);
  const novaMeta = getNovaMeta(form.nova_group ? parseInt(form.nova_group, 10) : null);
  const nutriMeta = getNutriscoreMeta(form.nutriscore_grade);
  const hasReviewImages = inReviewMode && Boolean(labelImage || ingredientsImage);

  const handleIngredientsOnlyFile = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (!file) return;

    setIngredientsScanning(true);
    setIngredientsScanError(null);
    try {
      const parsedSatFat = form.saturated_fat_g.trim() !== '' ? Number(form.saturated_fat_g.trim()) : NaN;
      const parsedServingWeight = form.serving_weight_g.trim() !== '' ? Number(form.serving_weight_g.trim()) : NaN;
      const res = await scanIngredientsLabel({
        ingredientsBlob: file,
        foodId: isEditing && editingFood ? editingFood.id : undefined,
        name: form.name,
        brand: form.brand,
        category: form.category,
        carbs_g: Number(form.carbs_g) || 0,
        sugar_g: Number(form.sugar_g) || 0,
        fat_g: Number(form.fat_g) || 0,
        saturated_fat_g: Number.isFinite(parsedSatFat) && parsedSatFat >= 0 ? parsedSatFat : null,
        protein_g: Number(form.protein_g) || 0,
        fiber_g: Number(form.fiber_g) || 0,
        serving_weight_g: Number.isFinite(parsedServingWeight) && parsedServingWeight > 0 ? parsedServingWeight : null,
      });
      if (!mountedRef.current) return;

      setForm((prev) => ({
        ...prev,
        ingredients_text: res.ingredients_text || prev.ingredients_text,
        solid_lag_min: res.matrix?.solid_lag_min ?? res.food?.solid_lag_min ?? prev.solid_lag_min,
        matrix_coupling: res.matrix?.matrix_coupling ?? res.food?.matrix_coupling ?? prev.matrix_coupling,
        viscosity: res.matrix?.viscosity ?? res.food?.viscosity ?? prev.viscosity,
        matrix_source: res.matrix?.matrix_source ?? res.food?.matrix_source ?? prev.matrix_source,
        matrix_rationale: res.matrix?.matrix_rationale ?? res.food?.matrix_rationale ?? prev.matrix_rationale,
      }));

      if (res.food) {
        await onSaved(res.food);
      }
      if (res.enrichment_error) {
        showNotification(
          `Extracted ingredients, but Food Matrix enrichment failed: ${res.enrichment_error}`,
          'error'
        );
      } else {
        showNotification('Scanned ingredients & enriched Food Matrix (llm_scan)', 'success');
      }
    } catch (err: unknown) {
      if (!mountedRef.current) return;
      const msg = errorMessage(err, 'Failed to scan ingredients photo');
      setIngredientsScanError(msg);
      showNotification(msg, 'error');
    } finally {
      if (mountedRef.current) {
        setIngredientsScanning(false);
      }
    }
  };

  const renderReviewImages = () => (
    <div className="scanner-review-images">
      {labelImage && (
        <div className="scanner-review-img-card">
          <div className="scanner-review-img-head">
            <span>Nutrition Facts</span>
            <span className="scanner-review-img-hint">
              <ZoomIn size={13} /> Click to zoom
            </span>
          </div>
          <button
            type="button"
            className="scanner-review-img-btn"
            onClick={() => setLightboxImage({ url: labelImage.dataUrl, title: 'Nutrition Facts' })}
          >
            <img src={labelImage.dataUrl} alt="Nutrition Facts reference" />
          </button>
        </div>
      )}
      {ingredientsImage && (
        <div className="scanner-review-img-card">
          <div className="scanner-review-img-head">
            <span>Ingredients</span>
            <span className="scanner-review-img-hint">
              <ZoomIn size={13} /> Click to zoom
            </span>
          </div>
          <button
            type="button"
            className="scanner-review-img-btn"
            onClick={() => setLightboxImage({ url: ingredientsImage.dataUrl, title: 'Ingredients' })}
          >
            <img src={ingredientsImage.dataUrl} alt="Ingredients reference" />
          </button>
        </div>
      )}
    </div>
  );

  // True when the last barcode lookup/preview flagged missing or suspect
  // Open Food Facts data. Clean OFF hits never show the banner or push VLM.
  const showSanityBanner = sanityIssues.length > 0 || vlmFallbackRequired;

  // Warning banner for suspect/missing OFF or USDA data: lists each sanity finding
  // via describeSanityIssue and recommends the Photo tab when the backend
  // asked for VLM verification. It never triggers extraction on its own.
  const sanitySourceLabel = form.source === 'usda_fdc' ? 'USDA FDC' : 'Open Food Facts';
  const renderSanityBanner = (promptPhotoTab: boolean) => (
    <div className="foodlib-alert-warn">
      <AlertTriangle size={15} />
      <div style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', minWidth: 0 }}>
        <strong>
          {vlmFallbackRequired
            ? `${sanitySourceLabel} data is missing or suspect — label verification recommended.`
            : `${sanitySourceLabel} data is flagged by the nutrition sanity checks.`}
        </strong>
        {sanityIssues.length > 0 && (
          <ul
            style={{
              margin: 0,
              paddingLeft: '1.15rem',
              fontSize: '0.82rem',
              color: 'var(--text-main)',
            }}
          >
            {sanityIssues.map((issue, i) => (
              <li key={`${issue.code}-${i}`}>{describeSanityIssue(issue)}</li>
            ))}
          </ul>
        )}
        <span style={{ fontSize: '0.8rem' }}>
          {vlmFallbackRequired
            ? 'Use the Label Photo (VLM) tab to scan the package and verify the macros before saving.'
            : 'Double-check the macros and serving size below before saving.'}
        </span>
        {promptPhotoTab && vlmFallbackRequired && (
          <button
            type="button"
            className="btn-secondary"
            style={{ alignSelf: 'flex-start' }}
            onClick={() => setActiveTab('photo')}
          >
            <Camera size={14} /> Scan Label Instead
          </button>
        )}
      </div>
    </div>
  );

  const renderReviewForm = () => (
    <form onSubmit={handleSubmitForm} className="scanner-review-form">
      {(form.source !== 'manual' || form.gi_clamped || scanConfidence !== null) && (
        <div className="scanner-review-banner">
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.5rem', flexWrap: 'wrap' }}>
            <span className={`source-pill source-pill-${srcMeta.tone}`}>{srcMeta.full}</span>
            {scanConfidence !== null && (
              <span className="gi-pill tabular-nums">
                Confidence {Math.round(scanConfidence * 100)}%
              </span>
            )}
            {form.gi_clamped && (
              <span className="gi-pill" style={{ color: 'var(--status-warn)', borderColor: 'var(--status-warn-border)' }}>
                Clamped for fat/macro load
              </span>
            )}
            {novaMeta && (
              <span
                className="quality-pill"
                title={isNovaComputed(form.nova_touched ? 'manual' : form.nova_source) ? `${novaMeta.label} — ${EST_SOURCE_TOOLTIP_NOVA}` : novaMeta.label}
                style={{ color: novaMeta.color, background: novaMeta.bg, borderColor: novaMeta.border }}
              >
                {novaMeta.short}
                {isNovaComputed(form.nova_touched ? 'manual' : form.nova_source) && (
                  <span className="quality-pill-est">est.</span>
                )}
              </span>
            )}
            {nutriMeta && (
              <span
                className="quality-pill"
                title={isNutriScoreComputed(form.nutriscore_touched ? 'manual' : form.nutriscore_source) ? `${nutriMeta.label} — ${EST_SOURCE_TOOLTIP}` : nutriMeta.label}
                style={{ color: nutriMeta.color, background: nutriMeta.bg, borderColor: nutriMeta.border }}
              >
                {nutriMeta.short}
                {isNutriScoreComputed(form.nutriscore_touched ? 'manual' : form.nutriscore_source) && (
                  <span className="quality-pill-est">est.</span>
                )}
              </span>
            )}
          </div>
          {!isEditing && (
            <button
              type="button"
              className="btn-ghost"
              onClick={() => {
                setInReviewMode(false);
                setScanConfidence(null);
                setLightboxImage(null);
              }}
            >
              ← Back to Scanner
            </button>
          )}
        </div>
      )}

      {existingMatch && (
        <div className="foodlib-existing-card" style={{ marginBottom: '0.85rem' }}>
          <div>
            <strong>Barcode matches "{existingMatch.name}"</strong>
            <span style={{ display: 'block', fontSize: '0.78rem', color: 'var(--text-muted)' }}>
              Already saved in your Food Library.
            </span>
          </div>
          <div style={{ display: 'flex', gap: '0.45rem' }}>
            {onSelectExisting && (
              <button
                type="button"
                className="btn-secondary"
                onClick={() => {
                  onSelectExisting(existingMatch);
                  onClose();
                }}
              >
                Open in Library
              </button>
            )}
          </div>
        </div>
      )}

      {showSanityBanner && renderSanityBanner(false)}

      {formError && (
        <div className="foodlib-alert-error">
          <AlertTriangle size={15} />
          <span>{formError}</span>
        </div>
      )}

      <div className="scanner-form-grid-2">
        <div className="input-group">
          <label>Food Name *</label>
          <input
            type="text"
            required
            value={form.name}
            onChange={(e) => {
              const nextName = e.target.value;
              setForm({
                ...form,
                name: nextName,
                ...( !isEditing && !form.caffeine_touched
                  ? { caffeine_mg: inferCaffeineMg(nextName) }
                  : {}),
              });
            }}
            placeholder="e.g. Organic Rolled Oats"
          />
        </div>
        <div className="input-group">
          <label>Brand</label>
          <input
            type="text"
            value={form.brand}
            onChange={(e) => setForm({ ...form, brand: e.target.value })}
            placeholder="e.g. H-E-B"
          />
        </div>

        <div className="input-group">
          <label>Category</label>
          <input
            type="text"
            list="foodlib-categories"
            value={form.category}
            onChange={(e) => setForm({ ...form, category: e.target.value })}
            placeholder="e.g. Breakfast"
          />
          <datalist id="foodlib-categories">
            {COMMON_FOOD_CATEGORIES.map((c) => (
              <option key={c} value={c} />
            ))}
          </datalist>
        </div>
        <div className="input-group">
          <label>Barcode (UPC / EAN)</label>
          <input
            type="text"
            value={form.barcode}
            onChange={(e) => setForm({ ...form, barcode: e.target.value })}
            placeholder="Optional barcode"
          />
        </div>

        <div className="input-group">
          <label>Serving Description *</label>
          <input
            type="text"
            required
            value={form.serving_desc}
            onChange={(e) => setForm({ ...form, serving_desc: e.target.value })}
            placeholder="e.g. 1 cup (40g)"
          />
        </div>
        <div className="input-group">
          <label>Serving Weight (g)</label>
          <input
            type="text"
            inputMode="decimal"
            autoComplete="off"
            value={form.serving_weight_g}
            onChange={(e) => {
              const v = e.target.value;
              setForm({ ...form, serving_weight_g: v });
              // Weight changes recompute auto-mode portion multipliers only.
              setPortionDrafts((prev) => applyAutoMultipliers(prev, v));
            }}
            placeholder="e.g. 40"
          />
        </div>
      </div>

      <FoodServingFields
        servingCount={form.serving_count}
        servingUnit={form.serving_unit}
        onServingCountChange={(v) => setForm({ ...form, serving_count: v, serving_count_touched: true })}
        onServingUnitChange={(v) => setForm({ ...form, serving_unit: v, serving_unit_touched: true })}
        baseWeightText={form.serving_weight_g}
        portions={portionDrafts}
        onPortionsChange={(next) => {
          setPortionDrafts(next);
          setPortionsTouched(true);
        }}
        error={portionsError}
      />

      <div className="scanner-macros-grid">
        <div className="input-group">
          <label>Carbs (g) *</label>
          <input
            type="number"
            required
            min="0"
            step="0.1"
            value={form.carbs_g}
            onChange={(e) => setForm({ ...form, carbs_g: parseFloat(e.target.value) || 0 })}
          />
        </div>
        <div className="input-group">
          <label>Sugar (g)</label>
          <input
            type="number"
            min="0"
            step="0.1"
            value={form.sugar_g}
            onChange={(e) => setForm({ ...form, sugar_g: parseFloat(e.target.value) || 0 })}
          />
        </div>
        <div className="input-group">
          <label>Fat (g)</label>
          <input
            type="number"
            min="0"
            step="0.1"
            value={form.fat_g}
            onChange={(e) => setForm({ ...form, fat_g: parseFloat(e.target.value) || 0 })}
          />
        </div>
        <div className="input-group">
          <label>Sat Fat (g)</label>
          <input
            type="number"
            min="0"
            step="0.1"
            value={form.saturated_fat_g}
            onChange={(e) => setForm({ ...form, saturated_fat_g: e.target.value })}
            placeholder="Optional"
          />
        </div>
        <div className="input-group">
          <label>Protein (g)</label>
          <input
            type="number"
            min="0"
            step="0.1"
            value={form.protein_g}
            onChange={(e) => setForm({ ...form, protein_g: parseFloat(e.target.value) || 0 })}
          />
        </div>
        <div className="input-group">
          <label>Fiber (g)</label>
          <input
            type="number"
            min="0"
            step="0.1"
            value={form.fiber_g}
            onChange={(e) => setForm({ ...form, fiber_g: parseFloat(e.target.value) || 0 })}
          />
        </div>
        <div className="input-group">
          <label>Caffeine (mg)</label>
          <input
            type="number"
            min="0"
            step="1"
            value={form.caffeine_mg}
            onChange={(e) =>
              setForm({
                ...form,
                caffeine_mg: Math.max(0, parseFloat(e.target.value) || 0),
                caffeine_touched: true,
              })
            }
            placeholder="0"
          />
        </div>
        <div className="input-group">
          <label>Alcohol (g)</label>
          <input
            type="number"
            min="0"
            step="0.5"
            value={form.alcohol_grams}
            onChange={(e) =>
              setForm({
                ...form,
                alcohol_grams: Math.max(0, parseFloat(e.target.value) || 0),
              })
            }
            placeholder="0"
          />
        </div>
      </div>

      <div className="scanner-macros-grid">
        <div className="input-group">
          <label>Physical Form</label>
          <select
            value={form.physical_form}
            onChange={(e) => setForm({ ...form, physical_form: e.target.value as FoodPhysicalForm })}
          >
            {PHYSICAL_FORMS.map((pf) => (
              <option key={pf.value} value={pf.value}>
                {pf.label}
              </option>
            ))}
          </select>
        </div>
        <div className="input-group">
          <label>NOVA Group (1–4)</label>
          <select
            value={form.nova_group}
            onChange={(e) => setForm({ ...form, nova_group: e.target.value, nova_touched: true })}
          >
            <option value="">Unknown</option>
            <option value="1">1 · Unprocessed</option>
            <option value="2">2 · Culinary</option>
            <option value="3">3 · Processed</option>
            <option value="4">4 · Ultra-Processed</option>
          </select>
        </div>
        <div className="input-group">
          <label>Nutri-Score</label>
          <select
            value={form.nutriscore_grade}
            onChange={(e) => setForm({ ...form, nutriscore_grade: e.target.value, nutriscore_touched: true })}
          >
            <option value="">Unknown</option>
            <option value="a">A (Best)</option>
            <option value="b">B</option>
            <option value="c">C</option>
            <option value="d">D</option>
            <option value="e">E (Lowest)</option>
          </select>
        </div>
        <div className="input-group">
          <label>Additives Count</label>
          <input
            type="number"
            min="0"
            step="1"
            value={form.additives_count}
            onChange={(e) => setForm({ ...form, additives_count: e.target.value })}
            placeholder="Optional"
          />
        </div>
        <div className="input-group">
          <label>Sodium (mg / serving)</label>
          <input
            type="number"
            min="0"
            step="1"
            value={form.sodium_mg}
            onChange={(e) => setForm({ ...form, sodium_mg: e.target.value })}
            placeholder="Optional — used for Nutri-Score"
          />
        </div>
      </div>

      <div className="input-group">
        <label>Glycemic Speed</label>
        <select
          value={form.gi_tier}
          onChange={(e) => {
            const tier = e.target.value;
            setForm({
              ...form,
              gi_tier: tier,
              glycemic_index: tier ? giTierToIndex(tier) : 0,
            });
          }}
        >
          {GI_TIERS.map((tier) => (
            <option key={tier.value} value={tier.value}>
              {tier.label}
            </option>
          ))}
        </select>
        {selectedTierMeta.examples && (
          <div style={{ fontSize: '0.78rem', color: 'var(--text-muted)', marginTop: '0.25rem', lineHeight: 1.4 }}>
            <strong>Examples:</strong> {selectedTierMeta.examples}
          </div>
        )}
      </div>

      <div className="scanner-form-grid-2">
        <div className="input-group">
          <label>GI Rationale</label>
          <input
            type="text"
            value={form.gi_rationale}
            onChange={(e) => setForm({ ...form, gi_rationale: e.target.value })}
            placeholder="Why this glycemic speed applies"
          />
        </div>
        <div className="input-group">
          <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '0.5rem', marginBottom: '0.25rem' }}>
            <label style={{ marginBottom: 0 }}>Ingredients</label>
            <button
              type="button"
              className={needsIngredientsScan(form.ingredients_text) ? 'primary' : 'btn-secondary'}
              style={{ padding: '0.22rem 0.55rem', fontSize: '0.74rem' }}
              disabled={ingredientsScanning}
              onClick={() => ingredientsScanInputRef.current?.click()}
            >
              {ingredientsScanning ? (
                <>
                  <RefreshCw size={12} className="spin" /> Scanning…
                </>
              ) : (
                <>
                  <Camera size={12} /> Scan Ingredients
                </>
              )}
            </button>
          </div>
          <input
            ref={ingredientsScanInputRef}
            type="file"
            accept="image/*"
            capture="environment"
            onChange={handleIngredientsOnlyFile}
            style={{ display: 'none' }}
            aria-label="Scan ingredients list photo"
          />
          <textarea
            rows={2}
            value={form.ingredients_text}
            onChange={(e) => setForm({ ...form, ingredients_text: e.target.value })}
            placeholder="Optional ingredients list (or tap Scan Ingredients)"
          />
          {ingredientsScanError && (
            <div style={{ fontSize: '0.75rem', color: 'var(--status-danger)', marginTop: '0.25rem' }}>
              {ingredientsScanError}
            </div>
          )}
          {hasFoodMatrix(form) && (
            <div style={{ fontSize: '0.74rem', color: 'var(--text-muted)', marginTop: '0.28rem' }}>
              Food Matrix ({formatFoodMatrixSource(form.matrix_source).short}): Lag{' '}
              {form.solid_lag_min?.toFixed(1)}m · Coupling {form.matrix_coupling?.toFixed(2)} ·
              Viscosity {form.viscosity?.toFixed(2)}
            </div>
          )}
        </div>
      </div>

      <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '0.65rem', marginTop: '0.5rem' }}>
        <button type="button" className="btn-secondary" onClick={onClose}>
          Cancel
        </button>
        <button type="submit" className="primary" disabled={saving}>
          {saving ? 'Saving…' : isEditing ? 'Update Food' : 'Save to Library'}
        </button>
      </div>
    </form>
  );

  return (
    <div className="modal-backdrop" onClick={(e) => e.target === e.currentTarget && onClose()}>
      <div className="modal-content" style={{ width: '95%', maxWidth: hasReviewImages ? '1120px' : '820px' }}>
        <div className="modal-header" style={{ borderBottom: '1px solid var(--border-subtle)', paddingBottom: '0.85rem' }}>
          <div>
            <h2 style={{ margin: 0 }}>{isEditing ? `Edit Food · ${editingFood?.name}` : 'Scan & Add Food'}</h2>
            <p style={{ margin: '0.18rem 0 0', fontSize: '0.8rem', color: 'var(--text-muted)' }}>
              {isEditing
                ? 'Update macros, serving metadata, or glycemic speed classification.'
                : 'Scan a barcode, search USDA FoodData Central, photograph a nutrition label, or enter manually — review before saving.'}
            </p>
          </div>
          <button type="button" onClick={onClose} className="modal-close" aria-label="Close">
            <X size={18} />
          </button>
        </div>

        {!isEditing && !inReviewMode && (
          <div className="tab-nav scanner-tab-nav" role="tablist" style={{ marginTop: '0.25rem' }}>
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'barcode'}
              className={`tab-btn ${activeTab === 'barcode' ? 'active' : ''}`}
              onClick={() => setActiveTab('barcode')}
            >
              <Barcode size={16} />
              <span>Barcode</span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'usda'}
              className={`tab-btn ${activeTab === 'usda' ? 'active' : ''}`}
              onClick={() => setActiveTab('usda')}
            >
              <Database size={16} />
              <span>USDA FDC</span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'photo'}
              className={`tab-btn ${activeTab === 'photo' ? 'active' : ''}`}
              onClick={() => setActiveTab('photo')}
            >
              <Camera size={16} />
              <span>Label Photo</span>
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'manual'}
              className={`tab-btn ${activeTab === 'manual' ? 'active' : ''}`}
              onClick={() => {
                setForm((prev) => ({ ...prev, source: 'manual' }));
                // Manual entry starts fresh: drop any barcode sanity verdict.
                setSanityIssues([]);
                setVlmFallbackRequired(false);
                setActiveTab('manual');
              }}
            >
              <Edit3 size={16} />
              <span>Manual</span>
            </button>
          </div>
        )}

        {inReviewMode || activeTab === 'manual' ? (
          hasReviewImages ? (
            <div className="scanner-review-split">
              {renderReviewImages()}
              {renderReviewForm()}
            </div>
          ) : (
            renderReviewForm()
          )
        ) : activeTab === 'barcode' ? (
          <div className="scanner-tab-body">
            <div className="scanner-barcode-bar">
              <div className="input-group" style={{ flex: 1 }}>
                <label>UPC / EAN Barcode</label>
                <div className="scanner-lookup-row">
                  <input
                    type="text"
                    value={barcodeInput}
                    onChange={(e) => setBarcodeInput(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') {
                        e.preventDefault();
                        handleLookupBarcode();
                      }
                    }}
                    placeholder="e.g. 004122069123 or scan with camera"
                  />
                  <button
                    type="button"
                    className="primary"
                    disabled={barcodeLoading}
                    onClick={() => handleLookupBarcode()}
                  >
                    <Search size={15} /> {barcodeLoading ? 'Looking up…' : 'Lookup'}
                  </button>
                  <button type="button" className="btn-secondary" onClick={handleToggleCamera}>
                    <Camera size={15} /> {cameraActive ? 'Stop Camera' : 'Camera'}
                  </button>
                </div>
              </div>
            </div>

            {cameraError && (
              <div className="foodlib-alert-warn">
                <AlertTriangle size={15} />
                <span>{cameraError}</span>
              </div>
            )}

            {cameraActive && (
              <div className="scanner-camera-box">
                <video ref={videoRef} playsInline muted className="scanner-video" />
                <div className="scanner-reticle" aria-hidden="true" />
                <div className="scanner-camera-hint">
                  {isNativeBarcodeDetectorSupported()
                    ? 'Native BarcodeDetector active — center UPC/EAN inside the frame'
                    : 'Scanline fallback decoder active — hold EAN-13/UPC-A horizontally in frame'}
                </div>
              </div>
            )}

            {barcodeError && (
              <div className="foodlib-alert-error">
                <AlertTriangle size={15} />
                <span>{barcodeError}</span>
              </div>
            )}

            {showSanityBanner && renderSanityBanner(true)}

            {existingMatch && (
              <div className="foodlib-existing-card">
                <div>
                  <div style={{ fontWeight: 700, color: 'var(--text-main)' }}>{existingMatch.name}</div>
                  <div style={{ fontSize: '0.8rem', color: 'var(--text-muted)', marginTop: '0.15rem' }}>
                    Already in your Food Library ({existingMatch.serving_desc} · C {existingMatch.carbs_g}g / F {existingMatch.fat_g}g / P {existingMatch.protein_g}g)
                  </div>
                </div>
                <div style={{ display: 'flex', gap: '0.5rem', flexWrap: 'wrap' }}>
                  {onSelectExisting && (
                    <button
                      type="button"
                      className="btn-secondary"
                      onClick={() => {
                        onSelectExisting(existingMatch);
                        onClose();
                      }}
                    >
                      View in Library
                    </button>
                  )}
                  <button
                    type="button"
                    className="primary"
                    onClick={() => {
                      setForm(formStateFromFood(existingMatch));
                      // Editing an existing match loads its full saved food,
                      // including saved named portions — never a bare preview.
                      setPortionDrafts(portionDraftsFromFood(existingMatch));
                      setPortionsTouched(false);
                      setPortionsError(null);
                      setInReviewMode(true);
                    }}
                  >
                    <Edit3 size={14} /> Open &amp; Edit
                  </button>
                </div>
              </div>
            )}

            <div className="scanner-helper-note">
              Queries Open Food Facts v3 first and falls back to USDA FoodData Central on misses or suspect macros (cached locally for 30 days), then runs BetaDaemon&apos;s GI safety clamp before review.
            </div>
          </div>
        ) : activeTab === 'usda' ? (
          <div className="scanner-tab-body">
            {vlmHealth && vlmHealth.usda_enabled === false ? (
              <div className="foodlib-alert-warn">
                <AlertTriangle size={15} />
                <span>
                  USDA FoodData Central lookup is disabled on the backend (<code>FOODLIB_USDA_API_KEY</code>).
                </span>
              </div>
            ) : (vlmHealth?.usda_using_demo_key || usdaUsingDemoKey) ? (
              <div className="scanner-vlm-status-row">
                <span className="scanner-status-pill">
                  <Database size={13} /> USDA FDC active (DEMO_KEY · rate-limited)
                </span>
              </div>
            ) : null}

            <div className="scanner-barcode-bar">
              <div className="input-group" style={{ flex: 1 }}>
                <label>Search USDA FoodData Central</label>
                <div className="scanner-lookup-row">
                  <input
                    type="text"
                    value={usdaQuery}
                    onChange={(e) => setUsdaQuery(e.target.value)}
                    onKeyDown={(e) => {
                      if (e.key === 'Enter') {
                        e.preventDefault();
                        void handleSearchUSDA();
                      }
                    }}
                    placeholder="e.g. rolled oats, honeycrisp apple, chobani"
                  />
                  <button
                    type="button"
                    className="primary"
                    disabled={usdaLoading || vlmHealth?.usda_enabled === false}
                    onClick={() => void handleSearchUSDA()}
                  >
                    <Search size={15} /> {usdaLoading ? 'Searching…' : 'Search USDA'}
                  </button>
                </div>
              </div>
            </div>

            <div className="scanner-usda-filters" role="group" aria-label="USDA dataset filter">
              {(
                [
                  { id: 'all', label: 'All Foods' },
                  { id: 'foundation', label: 'Whole / Foundation' },
                  { id: 'branded', label: 'Branded' },
                ] as const
              ).map((opt) => (
                <button
                  key={opt.id}
                  type="button"
                  className={`foodlib-cat-pill ${usdaDataType === opt.id ? 'active' : ''}`}
                  onClick={() => {
                    setUsdaDataType(opt.id);
                    if (usdaQuery.trim()) {
                      void handleSearchUSDA(usdaQuery, opt.id);
                    }
                  }}
                >
                  {opt.label}
                </button>
              ))}
            </div>

            {usdaError && (
              <div className="foodlib-alert-error">
                <AlertTriangle size={15} />
                <span>{usdaError}</span>
              </div>
            )}

            {usdaSearchedOnce && !usdaLoading && !usdaError && usdaResults.length === 0 && (
              <div className="foodlib-empty-list" style={{ padding: '1.25rem 0.75rem' }}>
                <p>No USDA FoodData Central matches found for &ldquo;{usdaQuery}&rdquo;.</p>
              </div>
            )}

            {usdaResults.length > 0 && (
              <div className="scanner-usda-results custom-scroll" aria-label="USDA search results">
                {usdaTotalHits !== null && (
                  <div className="scanner-helper-note" style={{ marginBottom: '0.25rem' }}>
                    Showing {usdaResults.length} of {usdaTotalHits.toLocaleString()} USDA matches — select one to review before saving.
                  </div>
                )}
                {usdaResults.map((item) => {
                  const p = item.preview;
                  const tierMeta = getGITierMeta(p.gi_tier);
                  const hasIssues = Boolean(p.sanity_issues && p.sanity_issues.length > 0);
                  return (
                    <button
                      key={item.fdc_id}
                      type="button"
                      className="scanner-usda-row"
                      onClick={() => handleSelectUSDAResult(item)}
                    >
                      <div className="scanner-usda-row-top">
                        <div className="foodlib-row-title-wrap">
                          <span className="foodlib-row-name">{p.name}</span>
                          {p.brand && <span className="foodlib-row-brand">{p.brand}</span>}
                        </div>
                        <div className="foodlib-row-badges">
                          <span className="source-pill source-pill-usda">USDA FDC</span>
                          {item.data_type && (
                            <span className="scanner-usda-type-pill">{item.data_type}</span>
                          )}
                          <span
                            className="gi-pill"
                            style={{ color: tierMeta.color, borderColor: tierMeta.color }}
                          >
                            {tierMeta.badge} {tierMeta.shortLabel}
                          </span>
                          {hasIssues && (
                            <span
                              className="gi-pill"
                              style={{
                                color: 'var(--status-warn)',
                                borderColor: 'var(--status-warn-border)',
                                background: 'var(--status-warn-soft)',
                              }}
                              title="Flagged by nutrition sanity checks"
                            >
                              <AlertTriangle size={11} /> Check macros
                            </span>
                          )}
                        </div>
                      </div>
                      <div className="foodlib-row-bottom">
                        <span className="foodlib-row-serving">
                          {p.category || 'Uncategorized'} · {p.serving_desc}
                        </span>
                        <span className="foodlib-row-macros tabular-nums">
                          C {p.carbs_g}g · F {p.fat_g}g · P {p.protein_g}g · Fib {p.fiber_g}g
                          {p.sodium_mg != null ? ` · Na ${p.sodium_mg}mg` : ''}
                        </span>
                      </div>
                    </button>
                  );
                })}
              </div>
            )}

            <div className="scanner-helper-note">
              Searches USDA FoodData Central (Foundation, SR Legacy, and Branded foods) and runs BetaDaemon&apos;s macro sanity checks &amp; GI safety clamp before review.
            </div>
          </div>
        ) : (
          <div className="scanner-tab-body">
            <div className="scanner-vlm-status-row">
              {healthLoading ? (
                <span className="scanner-status-pill">
                  <RefreshCw size={13} className="spin" /> Checking local VLM…
                </span>
              ) : vlmHealth?.vlm_reachable && vlmHealth?.vlm_model_available ? (
                <span className="scanner-status-pill scanner-status-ok">
                  <CheckCircle2 size={13} /> Local VLM Ready: {vlmHealth.vlm_model}
                </span>
              ) : vlmHealth?.vlm_reachable ? (
                <span className="scanner-status-pill scanner-status-warn">
                  <Cpu size={13} /> VLM online at {vlmHealth.vlm_url} — run `ollama pull {vlmHealth.vlm_model}`
                </span>
              ) : (
                <span className="scanner-status-pill scanner-status-warn">
                  <AlertTriangle size={13} /> Local VLM offline ({vlmHealth?.vlm_url || 'http://localhost:11434/v1'}) — ensure Ollama is running with {vlmHealth?.vlm_model || 'qwen3-vl:8b'}
                </span>
              )}
            </div>

            <div className="scanner-photo-grid">
              <div className="scanner-dropzone">
                <div className="scanner-dropzone-head">
                  <strong>1. Nutrition Facts Label *</strong>
                  <span>Required · Full-color crop</span>
                </div>
                {labelImage ? (
                  <div className="scanner-preview-box">
                    <img src={labelImage.dataUrl} alt="Cropped nutrition facts label" />
                    <div className="scanner-preview-actions">
                      <button
                        type="button"
                        className="btn-ghost"
                        onClick={() =>
                          labelRawUrlRef.current &&
                          setCropTarget({ slot: 'label', url: labelRawUrlRef.current })
                        }
                      >
                        <Crop size={13} /> Re-crop
                      </button>
                      <button
                        type="button"
                        className="btn-danger-subtle"
                        onClick={() => {
                          setLabelImage(null);
                          if (labelRawUrlRef.current) {
                            URL.revokeObjectURL(labelRawUrlRef.current);
                            labelRawUrlRef.current = null;
                          }
                        }}
                      >
                        <Trash2 size={13} /> Remove
                      </button>
                    </div>
                  </div>
                ) : (
                  <label className="scanner-upload-btn">
                    <Upload size={22} />
                    <span>Take Photo or Choose Image</span>
                    <small>JPEG / PNG — straightened in full color</small>
                    <input
                      type="file"
                      accept="image/*"
                      capture="environment"
                      hidden
                      onChange={(e) => {
                        handleFileChosen('label', e.target.files?.[0]);
                        e.target.value = '';
                      }}
                    />
                  </label>
                )}
              </div>

              <div className="scanner-dropzone">
                <div className="scanner-dropzone-head">
                  <strong>2. Ingredients Panel</strong>
                  <span>Optional · Improves GI classification</span>
                </div>
                {ingredientsImage ? (
                  <div className="scanner-preview-box">
                    <img src={ingredientsImage.dataUrl} alt="Cropped ingredients panel" />
                    <div className="scanner-preview-actions">
                      <button
                        type="button"
                        className="btn-ghost"
                        onClick={() =>
                          ingRawUrlRef.current &&
                          setCropTarget({ slot: 'ingredients', url: ingRawUrlRef.current })
                        }
                      >
                        <Crop size={13} /> Re-crop
                      </button>
                      <button
                        type="button"
                        className="btn-danger-subtle"
                        onClick={() => {
                          setIngredientsImage(null);
                          if (ingRawUrlRef.current) {
                            URL.revokeObjectURL(ingRawUrlRef.current);
                            ingRawUrlRef.current = null;
                          }
                        }}
                      >
                        <Trash2 size={13} /> Remove
                      </button>
                    </div>
                  </div>
                ) : (
                  <label className="scanner-upload-btn">
                    <FileImage size={22} />
                    <span>Add Ingredients Photo (Optional)</span>
                    <small>Helps detect oils, starches &amp; sweeteners</small>
                    <input
                      type="file"
                      accept="image/*"
                      capture="environment"
                      hidden
                      onChange={(e) => {
                        handleFileChosen('ingredients', e.target.files?.[0]);
                        e.target.value = '';
                      }}
                    />
                  </label>
                )}
              </div>
            </div>

            <div className="input-group" style={{ maxWidth: '320px' }}>
              <label>Barcode (Optional)</label>
              <input
                type="text"
                value={photoBarcode}
                onChange={(e) => setPhotoBarcode(e.target.value)}
                placeholder="Associate UPC/EAN with this scan"
              />
            </div>

            {vlmError && (
              <div className="foodlib-alert-error">
                <AlertTriangle size={15} />
                <span>{vlmError}</span>
              </div>
            )}

            {vlmFallbackRequired ? (
              <div className="foodlib-alert-warn" style={{ marginBottom: '0.5rem' }}>
                <AlertTriangle size={15} />
                <span>
                  Recommended fallback: the barcode lookup for this product flagged missing or
                  suspect Open Food Facts data. Capture the Nutrition Facts label above, then run
                  the extraction to verify the macros.
                </span>
              </div>
            ) : (
              <div className="scanner-helper-note" style={{ marginBottom: '0.5rem' }}>
                Optional: label extraction is only needed when Open Food Facts data is missing or
                suspect. Clean barcode lookups already carry verified macros and GI — no VLM pass
                required.
              </div>
            )}

            <div style={{ display: 'flex', justifyContent: 'flex-end', gap: '0.65rem' }}>
              <button type="button" className="btn-secondary" onClick={onClose}>
                Cancel
              </button>
              <button
                type="button"
                className="primary"
                disabled={!labelImage || vlmScanning}
                onClick={handleRunVLMScan}
              >
                <Sparkles size={15} />
                {vlmScanning ? 'Extracting Nutrition Facts…' : 'Extract with Local VLM'}
              </button>
            </div>
          </div>
        )}

        {cropTarget && (
          <PerspectiveCropper
            imageUrl={cropTarget.url}
            title={
              cropTarget.slot === 'label'
                ? 'Crop Nutrition Facts Label'
                : 'Crop Ingredients Panel'
            }
            onCancel={() => setCropTarget(null)}
            onConfirm={(res) => {
              if (cropTarget.slot === 'label') {
                setLabelImage(res);
              } else {
                setIngredientsImage(res);
              }
              setCropTarget(null);
            }}
          />
        )}

        {lightboxImage && (
          <div
            className="scanner-lightbox-overlay"
            role="dialog"
            aria-modal="true"
            aria-label={lightboxImage.title}
            onClick={(e) => e.target === e.currentTarget && setLightboxImage(null)}
          >
            <div className="scanner-lightbox-header">
              <span>{lightboxImage.title}</span>
              <button
                type="button"
                className="modal-close"
                aria-label="Close zoomed image"
                onClick={() => setLightboxImage(null)}
              >
                <X size={18} />
              </button>
            </div>
            <img
              src={lightboxImage.url}
              alt={lightboxImage.title}
              className="scanner-lightbox-img"
            />
          </div>
        )}
      </div>
    </div>
  );
};

export default ScanAddFoodModal;
