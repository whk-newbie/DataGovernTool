/**
 * 规则包格式识别与导出产物还原的单测（12 §3.1/§3.3）。
 *
 * 只测纯逻辑（不连后端）：格式推断决定后端用哪个解析器，二进制承载方式决定文件是否损坏，
 * 两者都是"错了就静默出坏数据"的关键点，因此单独覆盖。
 */
import { describe, expect, it } from 'vitest'

import { resolvePackageFormat, toExportArtifact, type ExportResult } from '@/api/qcPackage'

/** 造一个带文件名的 File（jsdom 提供 File 实现）。 */
function fileNamed(name: string): File {
  return new File([new Uint8Array([1, 2, 3])], name)
}

/**
 * 读取 Blob 字节。
 *
 * 注意：本仓库的 jsdom 版本未实现 `Blob.text()/arrayBuffer()`，故走 FileReader——
 * 这是测试环境的限制，不是浏览器行为差异。
 */
function readBlob(blob: Blob): Promise<Uint8Array> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(new Uint8Array(reader.result as ArrayBuffer))
    reader.onerror = () => reject(reader.error)
    reader.readAsArrayBuffer(blob)
  })
}

describe('resolvePackageFormat', () => {
  it('显式格式优先（含 .yml 与大小写与点前缀）', () => {
    expect(resolvePackageFormat('pkg.yaml', 'xlsx')).toBe('xlsx')
    expect(resolvePackageFormat(fileNamed('pkg.xlsx'), 'yaml')).toBe('yaml')
    expect(resolvePackageFormat(fileNamed('pkg.xlsx'), '.YML')).toBe('yaml')
    expect(resolvePackageFormat(fileNamed('pkg.yaml'), 'XLSX')).toBe('xlsx')
  })

  it('未显式指定时按文件名扩展名推断', () => {
    expect(resolvePackageFormat(fileNamed('rules.xlsx'))).toBe('xlsx')
    expect(resolvePackageFormat(fileNamed('RULES.XLSX'))).toBe('xlsx')
    expect(resolvePackageFormat(fileNamed('rules.yaml'))).toBe('yaml')
    expect(resolvePackageFormat(fileNamed('rules.yml'))).toBe('yaml')
    expect(resolvePackageFormat(fileNamed('rules.txt'))).toBe('yaml')
  })

  it('文本与二进制包体无文件名时回落 yaml（二进制须显式给 format）', () => {
    expect(resolvePackageFormat('format_version: "1.0"')).toBe('yaml')
    expect(resolvePackageFormat(new Uint8Array([0x50, 0x4b]))).toBe('yaml')
  })
})

describe('toExportArtifact', () => {
  it('YAML 走文本内容，文件名为 .yaml', async () => {
    const result: ExportResult = {
      export_job_id: 1,
      package_name: '规则包-20250927',
      format: 'yaml',
      content: 'format_version: "1.0"\n',
      total_rules: 1,
      total_rule_groups: 0,
      total_templates: 1,
    }
    const artifact = toExportArtifact(result)
    expect(artifact.fileName).toBe('规则包-20250927.yaml')
    expect(artifact.blob.type).toBe('application/yaml')
    expect(Buffer.from(await readBlob(artifact.blob)).toString('utf8')).toBe(result.content)
  })

  it('XLSX 走 base64 解码，逐字节还原（含 0x00/0xFF 等非 UTF-8 字节）', async () => {
    // 0x50 0x4B 0x03 0x04（ZIP 魔数）+ 0x00 0x80 0xFF：任何按 UTF-8 处理的路径都会损坏这些字节。
    const raw = new Uint8Array([0x50, 0x4b, 0x03, 0x04, 0x00, 0x80, 0xff, 0xfe])
    let binary = ''
    raw.forEach((byte) => {
      binary += String.fromCharCode(byte)
    })
    const result: ExportResult = {
      export_job_id: 2,
      package_name: '规则包-20250927',
      format: 'xlsx',
      content: '',
      content_base64: btoa(binary),
      file_size_bytes: raw.byteLength,
      total_rules: 1,
      total_rule_groups: 0,
      total_templates: 1,
    }
    const artifact = toExportArtifact(result)
    expect(artifact.fileName).toBe('规则包-20250927.xlsx')
    expect(artifact.blob.type).toBe(
      'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
    )
    expect(artifact.byteSize).toBe(raw.byteLength)
    expect(await readBlob(artifact.blob)).toEqual(raw)
  })

  it('XLSX 缺少 content_base64 时给出空产物而不是抛错（前端仍有失败提示）', () => {
    const artifact = toExportArtifact({
      export_job_id: 3,
      package_name: 'x',
      format: 'xlsx',
      content: '',
      total_rules: 0,
      total_rule_groups: 0,
      total_templates: 0,
    })
    expect(artifact.byteSize).toBe(0)
  })
})
