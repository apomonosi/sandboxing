# Scratch and test-case folders

Large test cases and their outputs rarely belong in the repository. The
**Folders** step of the wizard gives the sandbox:

- a **scratch folder** (writable): the agent writes outputs there, such as
  post-processed results you open in ParaView or FieldView;
- **test cases** (read-only): meshes and reference cases the agent reads but
  can't change.

Each is mounted at the **same path** in the sandbox as on your machine, so
a path the agent prints opens here as it is. A profile can declare them for
everyone in a team (`mounts:` with `writable: true`); the wizard lists the
profile's folders first.

Rules that keep review mode's promise:

- no folder that overlaps your project;
- no writable folder inside a git repository (the sandbox could write git
  hooks your git would run).

Files in a writable folder were written by the agent. Data files (VTK,
EnSight, CGNS, HDF5, CSV) are fine to open. Files that run code when
opened, such as ParaView state (`.pvsm`) and Python or shell scripts,
are worth reading first.

Each sandbox lists its folders under its name in the Sandboxes view, with
**Reveal in File Manager** and **Open Folder in New Window**.
