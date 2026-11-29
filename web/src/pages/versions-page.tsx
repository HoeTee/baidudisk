import {useCallback, useEffect, useState} from 'react'
import {HStack, Layout, LayoutContent, LayoutHeader, VStack} from '@astryxdesign/core/Layout'
import {Heading, Text} from '@astryxdesign/core/Text'
import {Button} from '@astryxdesign/core/Button'
import {Banner} from '@astryxdesign/core/Banner'
import {List, ListItem} from '@astryxdesign/core/List'
import {FileInput} from '@astryxdesign/core/FileInput'
import {
  downloadVersion,
  listVersions,
  replaceContent,
  restoreVersion,
  type FileVersion,
} from '../lifecycle-api'
import type {DiskFile} from '../session'

export default function VersionsPage({
  token,
  file,
  onBack,
  onLogout,
}: {
  token: string
  file: DiskFile
  onBack: () => void
  onLogout: () => void
}) {
  const [items, setItems] = useState<FileVersion[]>([])
  const [error, setError] = useState('')
  const [busyNo, setBusyNo] = useState<number | null>(null)
  const [replacement, setReplacement] = useState<File | null>(null)
  const [isReplacing, setIsReplacing] = useState(false)

  const load = useCallback(async () => {
    const listed = await listVersions(token, file.id)
    if (listed.status === 401) {
      onLogout()
      return
    }
    if (listed.status !== 200) {
      setError('读取版本历史失败。')
      return
    }
    setError('')
    setItems(listed.items)
  }, [file.id, onLogout, token])

  useEffect(() => {
    void load()
  }, [load])

  const replace = async () => {
    if (!replacement) {
      setError('先选择要保存为新版本的文件。')
      return
    }
    setIsReplacing(true)
    setError('')
    try {
      const result = await replaceContent(token, file.id, replacement)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 200) {
        setError('新版本没有保存。')
        return
      }
      setReplacement(null)
      await load()
    } finally {
      setIsReplacing(false)
    }
  }

  const openVersion = async (version: FileVersion) => {
    setError('')
    const result = await downloadVersion(token, file.name, file.id, version.version_no)
    if (result.status === 401) {
      onLogout()
      return
    }
    if (!result.ok) {
      setError('打开这个版本被拒绝。')
    }
  }

  const restore = async (version: FileVersion) => {
    setBusyNo(version.version_no)
    setError('')
    try {
      const result = await restoreVersion(token, file.id, version.version_no)
      if (result.status === 401) {
        onLogout()
        return
      }
      if (result.status !== 200) {
        setError('恢复这个版本没有完成。')
        return
      }
      await load()
    } finally {
      setBusyNo(null)
    }
  }

  return (
    <Layout
      height="fill"
      contentWidth={1000}
      header={
        <LayoutHeader hasDivider padding={4}>
          <HStack gap={4} vAlign="center" wrap="wrap">
            <Heading level={1}>版本历史</Heading>
            <Button label="返回文件" onClick={onBack} />
            <Button label="退出" onClick={onLogout} />
          </HStack>
        </LayoutHeader>
      }
      content={
        <LayoutContent role="main">
          <VStack gap={4}>
            <Text type="body">{file.name}</Text>
            <Text type="body" color="secondary">
              列表最多 100 条，包含当前内容。保存新版本后，上一份内容留在历史里。恢复一个历史版本时，现在的内容会成为一条新的历史记录。
            </Text>
            <FileInput
              label="选择新版本"
              placeholder="选择一个文件"
              value={replacement}
              onChange={(next) => setReplacement(next instanceof File ? next : null)}
            />
            <Button label="保存为新版本" variant="primary" isLoading={isReplacing} onClick={() => void replace()} />
            {error ? <Banner status="error" title={error} container="section" /> : null}
            {items.length === 0 ? (
              <Text type="body">没有版本记录。</Text>
            ) : (
              <List hasDividers>
                {items.map((item) => (
                  <ListItem
                    key={item.version_no}
                    label={item.is_current ? `版本 ${item.version_no}（当前）` : `版本 ${item.version_no}`}
                    description={
                      <Text type="supporting">{`${item.size_bytes} 字节，${item.created_at}`}</Text>
                    }
                    endContent={
                      <HStack gap={2}>
                        <Button label="打开" onClick={() => void openVersion(item)} />
                        {item.is_current ? null : (
                          <Button
                            label="恢复此版本"
                            isLoading={busyNo === item.version_no}
                            onClick={() => void restore(item)}
                          />
                        )}
                      </HStack>
                    }
                  />
                ))}
              </List>
            )}
          </VStack>
        </LayoutContent>
      }
    />
  )
}
