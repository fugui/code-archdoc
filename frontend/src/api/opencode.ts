import type { OpenCodeModelCatalogVO } from '../types';
import { apiRequest } from './client';

export async function getOpenCodeModels(): Promise<OpenCodeModelCatalogVO> {
  return apiRequest<OpenCodeModelCatalogVO>('/opencode/models');
}

export async function setOpenCodeDefaultModel(
  defaultModel: string,
): Promise<OpenCodeModelCatalogVO> {
  return apiRequest<OpenCodeModelCatalogVO>('/admin/opencode/default-model', {
    method: 'PUT',
    bodyData: { default_model: defaultModel },
  });
}

export async function reloadOpenCodeModels(): Promise<OpenCodeModelCatalogVO> {
  return apiRequest<OpenCodeModelCatalogVO>('/admin/opencode/reload', {
    method: 'POST',
  });
}
