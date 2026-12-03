import { describe, it, expect } from 'vitest';
import { supportsGroupOpenAIFast, normalizeGroupOpenAIFast } from '../groupsOpenAIFast';

describe('groupsOpenAIFast', () => {
  describe('supportsGroupOpenAIFast', () => {
    it('returns true for openai platform', () => {
      expect(supportsGroupOpenAIFast('openai')).toBe(true);
    });

    it('returns false for anthropic platform', () => {
      expect(supportsGroupOpenAIFast('anthropic')).toBe(false);
    });

    it('returns false for antigravity platform', () => {
      expect(supportsGroupOpenAIFast('antigravity')).toBe(false);
    });

    it('returns false for gemini platform', () => {
      expect(supportsGroupOpenAIFast('gemini')).toBe(false);
    });

    it('returns false for grok platform', () => {
      expect(supportsGroupOpenAIFast('grok')).toBe(false);
    });

    it('returns false for composite platform (V09 TBD)', () => {
      // V07: Composite not yet supported
      // V09: This will change
      expect(supportsGroupOpenAIFast('composite')).toBe(false);
    });

    it('returns false for undefined platform', () => {
      expect(supportsGroupOpenAIFast(undefined)).toBe(false);
    });

    it('returns false for empty string', () => {
      expect(supportsGroupOpenAIFast('')).toBe(false);
    });

    it('returns false for null', () => {
      expect(supportsGroupOpenAIFast(null as any)).toBe(false);
    });
  });

  describe('normalizeGroupOpenAIFast', () => {
    it('preserves flags for openai platform', () => {
      const group = {
        platform: 'openai',
        force_openai_fast: true,
        free_openai_fast: true,
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(true);
      expect(result.free_openai_fast).toBe(true);
    });

    it('clears flags for non-openai platform', () => {
      const group = {
        platform: 'anthropic',
        force_openai_fast: true,
        free_openai_fast: true,
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(false);
      expect(result.free_openai_fast).toBe(false);
    });

    it('clears flags when platform changes from openai to non-openai', () => {
      const group = {
        platform: 'antigravity',
        force_openai_fast: true,
        free_openai_fast: false,
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(false);
      expect(result.free_openai_fast).toBe(false);
    });

    it('handles group without platform field', () => {
      const group = {
        force_openai_fast: true,
        free_openai_fast: true,
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(false);
      expect(result.free_openai_fast).toBe(false);
    });

    it('handles group without flag fields', () => {
      const group = {
        platform: 'openai',
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(false);
      expect(result.free_openai_fast).toBe(false);
    });

    it('handles empty group object', () => {
      const group = {};
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(false);
      expect(result.free_openai_fast).toBe(false);
    });

    it('preserves other group fields', () => {
      const group = {
        id: 123,
        name: 'test-group',
        platform: 'openai',
        force_openai_fast: true,
        free_openai_fast: false,
        rate_multiplier: 1.5,
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.id).toBe(123);
      expect(result.name).toBe('test-group');
      expect(result.platform).toBe('openai');
      expect(result.rate_multiplier).toBe(1.5);
      expect(result.force_openai_fast).toBe(true);
      expect(result.free_openai_fast).toBe(false);
    });

    it('clears flags for undefined platform', () => {
      const group = {
        platform: undefined,
        force_openai_fast: true,
        free_openai_fast: true,
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(false);
      expect(result.free_openai_fast).toBe(false);
    });

    it('clears flags for null platform', () => {
      const group = {
        platform: null as any,
        force_openai_fast: true,
        free_openai_fast: true,
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(false);
      expect(result.free_openai_fast).toBe(false);
    });

    it('handles platform switch from openai to antigravity', () => {
      const group = {
        platform: 'antigravity',
        force_openai_fast: true,
        free_openai_fast: true,
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(false);
      expect(result.free_openai_fast).toBe(false);
    });

    it('handles platform switch from openai to gemini', () => {
      const group = {
        platform: 'gemini',
        force_openai_fast: true,
        free_openai_fast: true,
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(false);
      expect(result.free_openai_fast).toBe(false);
    });

    it('handles composite platform (V09 TBD)', () => {
      // V07: Composite not yet supported, flags should be cleared
      // V09: This will change to preserve flags
      const group = {
        platform: 'composite',
        force_openai_fast: true,
        free_openai_fast: true,
      };
      const result = normalizeGroupOpenAIFast(group);
      expect(result.force_openai_fast).toBe(false);
      expect(result.free_openai_fast).toBe(false);
    });
  });
});
