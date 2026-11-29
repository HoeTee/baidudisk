import {useEffect, useState} from 'react'
import {VStack, HStack} from '@astryxdesign/core/Layout'
import {Text, Heading} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {List, ListItem} from '@astryxdesign/core/List'
import {EmptyState} from '@astryxdesign/core/EmptyState'
import {CodeBlock} from '@astryxdesign/core/CodeBlock'
import {
  extractEntry,
  fetchEntry,
  listArchive,
  saveEntryBytes,
  type ArchiveEntry,
  type ArchiveListing,
} from '../archive'
import type {DiskFile} from '../session'

const TEXT_PREVIEW_BYTES = 64 * 1024

function formatBytes(value: number) {
  if (value >= 1024 ** 3) {
    return `${(value / 1024 ** 3).toFixed(2)} GiB`
  }
  if (value >= 1024 ** 2) {
    return `${(value / 1024 ** 2).toFixed(1)} MiB`
  }
  if (value >= 1024) {
    return `${(value / 1024).toFixed(1)} KiB`
  }
  return `${value} 字节`
}

function isTextPreview(entry: ArchiveEntry) {
  if (entry.is_directory || entry.uncompressed_bytes > TEXT_PREVIEW_BYTES) {
    return false
  }
  const lower = entry.name.toLowerCase()
  return ['.txt', '.md', '.json', '.csv', '.log', '.xml', '.html', '.css', '.js', '.ts', '.rs', '.py', '.toml', '.yml', '.yaml'].some(
    (suffix) => lower.endsWith(suffix),
  )
}

export default function ArchivePanel({
  token,
  file,
  folderId,
  onBack,
  onLogout,
  onExtracted,
}: {
  token: string
  file: DiskFile
  folderId: string
  onBack: () => void
  onLogout: () => void
  onExtracted: () => void
}) {
  const [listing, setListing] = useState<ArchiveListing | null>(null)
  const [error, setError] = useState('')
  const [notice, setNotice] = useState('')
  const [busyIndex, setBusyIndex] = useState<number | null>(null)
  const [preview, setPreview] = useState<{name: string; text: string} | null>(null)

  useEffect(() => {
    let active = true
    void (async () => {
      const result = await listArchive(token, file.id)
      if (!active) {
        return
      }
      if (!result.ok) {
        if (result.status === 401) {
          onLogout()
          return
        }
        setError(result.message)
        return
      }
      setListing(result.listing)
    })()
    return () => {
      active = false
    }
  }, [file.id, onLogout, token])

  const take = async (entry: ArchiveEntry) => {
    setError('')
    setNotice('')
    setBusyIndex(entry.index)
    try {
      const result = await extractEntry(token, file.id, entry.index, folderId)
      if (!result.ok) {
        if (result.status === 401) {
          onLogout()
          return
        }
        setError(result.message)
        return
      }
      setNotice(`已将 ${result.name || entry.name} 取出到当前文件夹。`)
      onExtracted()
    } finally {
      setBusyIndex(null)
    }
  }

  const openEntry = async (entry: ArchiveEntry) => {
    setError('')
    setNotice('')
    setPreview(null)
    setBusyIndex(entry.index)
    try {
      const result = await fetchEntry(token, file.id, entry.index)
      if (!result.ok || !result.bytes) {
        if (result.status === 401) {
          onLogout()
          return
        }
        setError(result.message)
        return
      }
      if (isTextPreview(entry)) {
        setPreview({name: entry.name, text: new TextDecoder().decode(result.bytes)})
        return
      }
      saveEntryBytes(entry.name, result.bytes)
    } finally {
      setBusyIndex(null)
    }
  }

  return (
    <VStack gap={4}>
      <HStack gap={3} vAlign="center">
        <Button label="返回文件" onClick={onBack} />
        <Heading level={2}>{file.name}</Heading>
      </HStack>
      <Text type="body" color="secondary">
        {listing
          ? `${listing.format.toUpperCase()}，${listing.file_count} 个文件，${formatBytes(listing.archive_bytes)}。一次最多 5000 个文件，单个压缩包 16 GiB。`
          : '正在读取压缩包内容。'}
      </Text>
      {error ? <Banner status="error" title={error} container="section" /> : null}
      {notice ? <Banner status="success" title={notice} container="section" /> : null}
      {preview ? (
        <CodeBlock
          code={preview.text}
          language="plaintext"
          title={preview.name}
          hasLanguageLabel={false}
          isWrapped
          width="100%"
          isCollapsible
        />
      ) : null}
      {!listing && !error ? <Text type="body">正在列出压缩包里的文件。</Text> : null}
      {listing && listing.entries.length === 0 ? (
        <EmptyState title="压缩包是空的" description="里面没有可以取出的文件。" />
      ) : null}
      {listing && listing.entries.length > 0 ? (
        <List hasDividers>
          {listing.entries.map((entry) => (
            <ListItem
              key={entry.index}
              label={entry.name}
              description={
                entry.is_directory ? '文件夹' : `${formatBytes(entry.uncompressed_bytes)}`
              }
              endContent={
                entry.is_directory ? undefined : (
                  <HStack gap={2}>
                    <Button
                      label={isTextPreview(entry) ? '预览' : '下载此文件'}
                      size="sm"
                      isLoading={busyIndex === entry.index}
                      onClick={() => void openEntry(entry)}
                    />
                    <Button
                      label="取出"
                      size="sm"
                      variant="primary"
                      isLoading={busyIndex === entry.index}
                      onClick={() => void take(entry)}
                    />
                  </HStack>
                )
              }
            />
          ))}
        </List>
      ) : null}
    </VStack>
  )
}
