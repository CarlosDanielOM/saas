import { Injectable, inject } from '@angular/core';
import type * as THREE from 'three';
import { ThreeQualityService } from './three-quality.service';

// Values of THREE.NoToneMapping / THREE.ACESFilmicToneMapping. Kept as literals so this
// service never loads three.js; the `typeof` types make tsc flag any drift.
const NO_TONE_MAPPING: typeof THREE.NoToneMapping = 0;
const ACES_FILMIC_TONE_MAPPING: typeof THREE.ACESFilmicToneMapping = 4;

// Same result as `material instanceof THREE.MeshStandardMaterial` (MeshPhysicalMaterial
// included) without a value import of three.js.
function isMeshStandardMaterial(material: THREE.Material): material is THREE.MeshStandardMaterial {
  return (material as Partial<THREE.MeshStandardMaterial>).isMeshStandardMaterial === true;
}

@Injectable({
  providedIn: 'root'
})
export class ThreeQualityHelperService {
  private readonly qualityService = inject(ThreeQualityService);

  applyQualityToRenderer(renderer: THREE.WebGLRenderer): void {
    const profile = this.qualityService.getQualityProfile();

    renderer.setPixelRatio(this.qualityService.getPixelRatio());
    renderer.shadowMap.enabled = profile.shadows !== false;
    if (profile.shadows !== false) {
      renderer.shadowMap.type = profile.shadows;
    }

    renderer.toneMapping = profile.postProcessing ? ACES_FILMIC_TONE_MAPPING : NO_TONE_MAPPING;
    renderer.toneMappingExposure = profile.postProcessing ? 1 : 0.95;
  }

  createOptimizedMaterial<T extends THREE.Material>(baseMaterial: T): T {
    const profile = this.qualityService.getQualityProfile();
    const material = baseMaterial.clone() as T;

    if (isMeshStandardMaterial(material)) {
      if (profile.shaderQuality === 'basic') {
        material.roughness = 1;
        material.metalness = 0;
      }

      if (profile.shaderQuality === 'standard') {
        material.roughness = Math.min(material.roughness, 0.8);
      }
    }

    return material;
  }

  shouldEnablePostProcessing(): boolean {
    return this.qualityService.isPostProcessingEnabled();
  }

  getMaxTextureSize(baseSize: number): number {
    return Math.round(baseSize * this.qualityService.getTextureResolution());
  }

  notifyPerformanceIssue(): void {
    this.qualityService.forcePerformanceCheck();
  }
}
