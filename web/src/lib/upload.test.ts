import { describe, expect, it } from 'vitest'

import { filesFromFolder, includedFiles, slugFromName, type UploadFile } from './upload'

function fakeFile(path: string, content: string): File {
  const file = new File([content], path.split('/').pop() ?? path, { type: 'text/plain' })
  Object.defineProperty(file, 'webkitRelativePath', { value: path })
  return file
}

describe('filesFromFolder', () => {
  it('strips the chosen folder name from webkitRelativePath and reports the folder name', async () => {
    const { folderName, files } = await filesFromFolder([
      fakeFile('my-skill/SKILL.md', 'skill'),
      fakeFile('my-skill/scripts/run.sh', 'run'),
    ])
    expect(folderName).toBe('my-skill')
    expect(files.map((f) => f.path)).toEqual(['SKILL.md', 'scripts/run.sh'])
    expect(files.every((f) => f.include)).toBe(true)
    expect(files[0].size).toBe(5)
    expect(new TextDecoder().decode(files[0].bytes ?? undefined)).toBe('skill')
  })

  it('refuses a folder over the server limits before reading any file', async () => {
    // Fake Files with just a name and a size whose arrayBuffer throws if it is ever called.
    const unreadable = (path: string, size: number): File => {
      const file = new File([], path.split('/').pop() ?? path)
      Object.defineProperty(file, 'size', { value: size })
      Object.defineProperty(file, 'webkitRelativePath', { value: path })
      file.arrayBuffer = () => {
        throw new Error('a file was read')
      }
      return file
    }
    const tooMany = Array.from({ length: 1001 }, (_, i) => unreadable(`s/f${i}.txt`, 1))
    await expect(filesFromFolder(tooMany)).rejects.toThrow('More than 1000 files.')
    await expect(filesFromFolder([unreadable('s/SKILL.md', 5 * 1024 * 1024 + 1)])).rejects.toThrow('A file is over 5 MB: SKILL.md.')
    // 11 files of 5 MB each: 55 MB in total, every file under 5 MB.
    const eleven = Array.from({ length: 11 }, (_, i) => unreadable(`s/f${i}.bin`, 5 * 1024 * 1024))
    await expect(filesFromFolder(eleven)).rejects.toThrow('The skill is over 50 MB.')
    // Exactly at the limits is accepted (10 files of 5 MB = 50 MB), and then the files are read.
    const atLimit = Array.from({ length: 10 }, (_, i) => unreadable(`s/f${i}.bin`, 5 * 1024 * 1024))
    await expect(filesFromFolder(atLimit)).rejects.toThrow('a file was read')
  })

  it('ignored files (.DS_Store, __MACOSX/) do not count toward the count, per-file or total limits', async () => {
    // A File whose size is faked (the bytes stay empty, so reading it is cheap).
    const sized = (path: string, size: number): File => {
      const file = fakeFile(path, '')
      Object.defineProperty(file, 'size', { value: size })
      return file
    }
    // 1001 files, 2 of them ignored: 999 included, so within the 1000-file limit.
    const many = Array.from({ length: 999 }, (_, i) => fakeFile(`s/f${i}.txt`, 'x'))
    many.push(sized('s/.DS_Store', 1), sized('s/__MACOSX/._f0.txt', 1))
    const { files } = await filesFromFolder(many)
    expect(files).toHaveLength(1001)
    expect(files.filter((f) => f.include)).toHaveLength(999)

    // An oversized ignored file is fine.
    const { files: withOversizedIgnored } = await filesFromFolder([
      fakeFile('s/SKILL.md', 'skill'),
      sized('s/.DS_Store', 5 * 1024 * 1024 + 1),
      sized('s/__MACOSX/._SKILL.md', 5 * 1024 * 1024 + 1),
    ])
    expect(withOversizedIgnored.filter((f) => f.include)).toHaveLength(1)

    // Ignored files don't count toward the 50 MB total either: 10 x 5 MB included (exactly 50 MB) plus a 5 MB
    // ignored file would be 55 MB if it counted.
    const atLimit = Array.from({ length: 10 }, (_, i) => sized(`s/f${i}.bin`, 5 * 1024 * 1024))
    atLimit.push(sized('s/.DS_Store', 5 * 1024 * 1024))
    const { files: atLimitFiles } = await filesFromFolder(atLimit)
    expect(atLimitFiles.filter((f) => f.include)).toHaveLength(10)
  })

  it('leaves .DS_Store and __MACOSX/ unchecked instead of dropping them', async () => {
    const { files } = await filesFromFolder([
      fakeFile('my-skill/SKILL.md', 'skill'),
      fakeFile('my-skill/.DS_Store', 'junk'),
      fakeFile('my-skill/__MACOSX/._SKILL.md', 'junk'),
      fakeFile('my-skill/sub/.DS_Store', 'junk'),
    ])
    const included = Object.fromEntries(files.map((f) => [f.path, f.include]))
    expect(included).toEqual({
      '.DS_Store': false,
      'SKILL.md': true,
      '__MACOSX/._SKILL.md': false,
      'sub/.DS_Store': false,
    })
  })
})

describe('ignored files are not read', () => {
  // A File that counts its reads.
  const counted = (path: string, content: string, reads: Record<string, number>): File => {
    const file = fakeFile(path, content)
    const read = file.arrayBuffer.bind(file)
    file.arrayBuffer = () => {
      reads[path] = (reads[path] ?? 0) + 1
      return read()
    }
    return file
  }

  it('lists ignored files with their size and null bytes, reading only the included ones', async () => {
    const reads: Record<string, number> = {}
    const { files } = await filesFromFolder([
      counted('s/SKILL.md', 'skill', reads),
      counted('s/.DS_Store', 'junk!', reads),
      counted('s/__MACOSX/._SKILL.md', 'mac', reads),
    ])
    expect(reads).toEqual({ 's/SKILL.md': 1 })
    expect(files.map((f) => [f.path, f.include, f.size, f.bytes === null])).toEqual([
      ['.DS_Store', false, 5, true],
      ['SKILL.md', true, 5, false],
      ['__MACOSX/._SKILL.md', false, 3, true],
    ])
  })

  it('includedFiles: reuses bytes read, reads an included ignored file once, skips unchecked', async () => {
    const reads: Record<string, number> = {}
    const { files } = await filesFromFolder([
      counted('s/SKILL.md', 'skill', reads),
      counted('s/notes.md', 'notes', reads),
      counted('s/.DS_Store', 'junk', reads),
      counted('s/__MACOSX/._SKILL.md', 'mac', reads),
    ])
    // The user includes .DS_Store and unchecks notes.md.
    const chosen = files.map((f) =>
      f.path === '.DS_Store' ? { ...f, include: true } : f.path === 'notes.md' ? { ...f, include: false } : f,
    )
    const out = await includedFiles(chosen)
    expect(out.map((f) => [f.path, new TextDecoder().decode(f.bytes)])).toEqual([
      ['.DS_Store', 'junk'],
      ['SKILL.md', 'skill'],
    ])
    expect(reads).toEqual({ 's/SKILL.md': 1, 's/notes.md': 1, 's/.DS_Store': 1 })
  })

  it('includedFiles: checks the limits on the included set before reading anything', async () => {
    const MB5 = 5 * 1024 * 1024
    // Files whose size is faked; reading one is counted (and its bytes stay empty).
    const reads: Record<string, number> = {}
    const sized = (path: string, size: number): File => {
      const file = counted(path, '', reads)
      Object.defineProperty(file, 'size', { value: size })
      return file
    }
    const include = (files: UploadFile[], path: string) =>
      files.map((f) => (f.path === path ? { ...f, include: true } : f))

    // includedFiles refuses with the message and reads nothing.
    const refused = async (files: UploadFile[], message: string) => {
      const before = { ...reads }
      await expect(includedFiles(include(files, '.DS_Store'))).rejects.toThrow(message)
      expect(reads).toEqual(before)
    }

    // Per file: an oversized .DS_Store was fine while unchecked; included, it is refused.
    const one = await filesFromFolder([sized('s/SKILL.md', 1), sized('s/.DS_Store', MB5 + 1)])
    await refused(one.files, 'A file is over 5 MB: .DS_Store.')
    // Total: 10 x 5 MB included is exactly 50 MB; a 1-byte .DS_Store makes it more.
    const total = await filesFromFolder([
      ...Array.from({ length: 10 }, (_, i) => sized(`s/f${i}.bin`, MB5)),
      sized('s/.DS_Store', 1),
    ])
    await refused(total.files, 'The skill is over 50 MB.')
    // Count: 1000 included files plus the .DS_Store make 1001.
    const many = await filesFromFolder([
      ...Array.from({ length: 1000 }, (_, i) => sized(`s/f${i}.txt`, 1)),
      sized('s/.DS_Store', 1),
    ])
    await refused(many.files, 'More than 1000 files.')
    expect(reads['s/.DS_Store']).toBeUndefined()
  })

  it('includedFiles: a read that fails names the file and keeps the cause', async () => {
    const reads: Record<string, number> = {}
    const gone = counted('s/.DS_Store', 'junk', reads)
    const cause = new DOMException('The file changed.', 'NotReadableError')
    gone.arrayBuffer = () => Promise.reject(cause)
    const { files } = await filesFromFolder([counted('s/SKILL.md', 'skill', reads), gone])
    const chosen = files.map((f) => (f.path === '.DS_Store' ? { ...f, include: true } : f))
    const err = await includedFiles(chosen).then(
      () => null,
      (e: unknown) => e,
    )
    expect(err).toBeInstanceOf(Error)
    expect((err as Error).message).toBe("Couldn't read .DS_Store. Choose the folder again.")
    expect((err as Error).cause).toBe(cause)
  })
})

describe('slugFromName', () => {
  it('strips .tar.gz and .tgz and makes a slug', () => {
    expect(slugFromName('My Skill.tar.gz')).toBe('my-skill')
    expect(slugFromName('My_Skill.tgz')).toBe('my-skill')
    expect(slugFromName('PDF helper')).toBe('pdf-helper')
    expect(slugFromName('--Weird--Name--')).toBe('weird-name')
    expect(slugFromName('a'.repeat(80)).length).toBe(64)
  })
})
